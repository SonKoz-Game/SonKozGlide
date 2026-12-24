package divert

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/SonKoz-Game/SonKozGlide/internal/desync"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName  = "WinDivert"
	devicePath   = `\\.\WinDivert`
	installMutex = "WinDivertDriverInstallMutex"
	mutexWait    = 10 * time.Second

	magicDLL     = 0x4C4C447669645724
	magicSYS     = 0x5359537669645723
	majorVersion = 2
	minorVersion = 2
	priorityMax  = 30000

	metaSize    = 80
	batchSize   = 64
	batchBytes  = 128 * 1024
	ioctlLength = 16

	ioctlInitialize = 0x12<<16 | 3<<14 | 0x921<<2 | 2
	ioctlStartup    = 0x12<<16 | 3<<14 | 0x922<<2 | 1
	ioctlRecv       = 0x12<<16 | 1<<14 | 0x923<<2 | 2
	ioctlSend       = 0x12<<16 | 3<<14 | 0x924<<2 | 1
	ioctlShutdown   = 0x12<<16 | 3<<14 | 0x927<<2 | 1

	shutdownReceive = 1

	// Bits of the flag byte in a packet's address.
	addressFlags   = 10
	validChecksums = 0x20 | 0x40 | 0x80
)

// Handle is an open capture. The packets it selects reach the network only
// through Send; closing it lets everything pass again.
type Handle struct {
	device windows.Handle

	recvMu   sync.Mutex
	recvArea area
	sendMu   sync.Mutex
	sendArea area

	closeOnce sync.Once
}

// area is memory outside the Go heap, because the driver is handed addresses
// as plain numbers and writes to them later.
type area struct {
	base    uintptr
	pending *windows.Overlapped
	metas   []byte
	length  *uint32
	packets []byte
}

func newArea() (area, error) {
	const head = batchSize*metaSize + 64
	base, err := windows.VirtualAlloc(0, head+batchBytes, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE)
	if err != nil {
		return area{}, err
	}
	memory := unsafe.Slice((*byte)(outsidePointer(base)), head+batchBytes)
	pending := (*windows.Overlapped)(unsafe.Pointer(&memory[batchSize*metaSize+16]))
	if pending.HEvent, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		_ = windows.VirtualFree(base, 0, windows.MEM_RELEASE)
		return area{}, err
	}
	return area{
		base:    base,
		pending: pending,
		metas:   memory[:batchSize*metaSize],
		length:  (*uint32)(unsafe.Pointer(&memory[batchSize*metaSize])),
		packets: memory[head:],
	}, nil
}

// outsidePointer converts an address the Go heap does not own.
func outsidePointer(address uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&address))
}

func (a area) free() {
	if a.base != 0 {
		_ = windows.CloseHandle(a.pending.HEvent)
		_ = windows.VirtualFree(a.base, 0, windows.MEM_RELEASE)
	}
}

// Open starts capturing. driver is the full path of the .sys file, used when
// the driver is not loaded yet.
func Open(driver string) (*Handle, error) {
	device, err := openDevice()
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		if err := startDriver(driver); err != nil {
			return nil, fmt.Errorf("driver: %w", err)
		}
		device, err = openDevice()
	}
	if err != nil {
		return nil, fmt.Errorf("device: %w", err)
	}

	h := &Handle{device: device}
	if err := h.prepare(); err != nil {
		h.release()
		return nil, err
	}
	return h, nil
}

func openDevice() (windows.Handle, error) {
	path, err := windows.UTF16PtrFromString(devicePath)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
}

func (h *Handle) prepare() error {
	var err error
	if h.recvArea, err = newArea(); err != nil {
		return err
	}
	if h.sendArea, err = newArea(); err != nil {
		return err
	}

	var request [ioctlLength]byte
	binary.LittleEndian.PutUint32(request[4:], priorityMax)
	version := h.sendArea.packets[:64]
	binary.LittleEndian.PutUint64(version, magicDLL)
	binary.LittleEndian.PutUint32(version[8:], majorVersion)
	binary.LittleEndian.PutUint32(version[12:], minorVersion)
	binary.LittleEndian.PutUint32(version[16:], uint32(8*unsafe.Sizeof(uintptr(0))))
	if _, err := h.control(ioctlInitialize, request, version, h.sendArea.pending); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if binary.LittleEndian.Uint64(version) != magicSYS || binary.LittleEndian.Uint32(version[8:]) != majorVersion {
		return errors.New("another version of the WinDivert driver is loaded")
	}

	request = [ioctlLength]byte{}
	binary.LittleEndian.PutUint64(request[:], flagsEverything)
	program := h.sendArea.packets[:copy(h.sendArea.packets, encode(compile(captureFilter())))]
	if _, err := h.control(ioctlStartup, request, program, h.sendArea.pending); err != nil {
		return fmt.Errorf("filter: %w", err)
	}
	return nil
}

// control runs one request and waits for it. The driver copies the request at
// once, but uses buffer and pending until it is done, so those must not live
// in memory that Go may move.
func (h *Handle) control(code uint32, request [ioctlLength]byte, buffer []byte, pending *windows.Overlapped) (uint32, error) {
	pending.Internal, pending.InternalHigh, pending.Offset, pending.OffsetHigh = 0, 0, 0, 0
	var out *byte
	if len(buffer) > 0 {
		out = &buffer[0]
	}
	var done uint32
	err := windows.DeviceIoControl(h.device, code, &request[0], ioctlLength, out, uint32(len(buffer)), &done, pending)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		err = windows.GetOverlappedResult(h.device, pending, &done, true)
	}
	return done, err
}

// Receive waits for captured packets. The slices are valid until the next
// call. It fails once Shutdown was called and the queue is empty.
func (h *Handle) Receive(packets [][]byte, metas []desync.Meta) ([][]byte, []desync.Meta, error) {
	h.recvMu.Lock()
	defer h.recvMu.Unlock()

	a := h.recvArea
	if a.base == 0 {
		return nil, nil, windows.ERROR_INVALID_HANDLE
	}
	*a.length = uint32(len(a.metas))
	var request [ioctlLength]byte
	binary.LittleEndian.PutUint64(request[:], uint64(a.base))
	binary.LittleEndian.PutUint64(request[8:], uint64(uintptr(unsafe.Pointer(a.length))))
	n, err := h.control(ioctlRecv, request, a.packets, a.pending)
	if err != nil {
		return nil, nil, err
	}

	packets, metas = packets[:0], metas[:0]
	rest := a.packets[:n]
	for i := 0; i < int(*a.length)/metaSize && len(rest) > 0; i++ {
		size := desync.PacketLength(rest)
		if size == 0 {
			size = len(rest)
		}
		packets = append(packets, rest[:size])
		metas = append(metas, desync.Meta(a.metas[i*metaSize:]))
		rest = rest[size:]
	}
	return packets, metas, nil
}

// Send puts packets on the network in order.
func (h *Handle) Send(out []desync.Out) error {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()

	a := h.sendArea
	if a.base == 0 {
		return windows.ERROR_INVALID_HANDLE
	}
	var failure error
	for len(out) > 0 {
		count, size := 0, 0
		for count < len(out) && count < batchSize && size+len(out[count].Data) <= len(a.packets) {
			o := out[count]
			copy(a.packets[size:], o.Data)
			size += len(o.Data)
			meta := a.metas[count*metaSize : (count+1)*metaSize]
			copy(meta, o.Meta[:])
			if o.Built {
				meta[addressFlags] |= validChecksums
			}
			count++
		}
		if count == 0 {
			out = out[1:]
			failure = windows.ERROR_INSUFFICIENT_BUFFER
			continue
		}
		var request [ioctlLength]byte
		binary.LittleEndian.PutUint64(request[:], uint64(a.base))
		binary.LittleEndian.PutUint64(request[8:], uint64(count*metaSize))
		if _, err := h.control(ioctlSend, request, a.packets[:size], a.pending); err != nil {
			failure = err
		}
		out = out[count:]
	}
	return failure
}

// Shutdown stops capturing. Receive still returns what is queued.
func (h *Handle) Shutdown() error {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	if h.sendArea.base == 0 {
		return windows.ERROR_INVALID_HANDLE
	}
	var request [ioctlLength]byte
	binary.LittleEndian.PutUint32(request[:], shutdownReceive)
	_, err := h.control(ioctlShutdown, request, nil, h.sendArea.pending)
	return err
}

// Close ends the capture. A Receive in progress is stopped first.
func (h *Handle) Close() {
	h.closeOnce.Do(func() {
		_ = h.Shutdown()
		_ = windows.CancelIoEx(h.device, nil)
		h.release()
	})
}

func (h *Handle) release() {
	h.recvMu.Lock()
	defer h.recvMu.Unlock()
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	_ = windows.CloseHandle(h.device)
	h.recvArea.free()
	h.sendArea.free()
	h.device = windows.InvalidHandle
	h.recvArea, h.sendArea = area{}, area{}
}

// startDriver loads the driver the way WinDivert.dll does, so it coexists with
// other programs that use the same driver.
func startDriver(path string) error {
	// A Windows mutex belongs to the thread that took it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	name, err := windows.UTF16PtrFromString(installMutex)
	if err != nil {
		return err
	}
	mutex, err := windows.CreateMutex(nil, false, name)
	if mutex == 0 {
		return err
	}
	defer windows.CloseHandle(mutex)
	if state, err := windows.WaitForSingleObject(mutex, uint32(mutexWait.Milliseconds())); err != nil {
		return err
	} else if state == uint32(windows.WAIT_TIMEOUT) {
		return errors.New("another program is still installing it")
	}
	defer windows.ReleaseMutex(mutex)

	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()

	service, err := openOrCreateService(manager, path)
	if err != nil {
		return err
	}
	defer service.Close()

	err = windows.StartService(service.Handle, 0, nil)
	if isStaleEntry(err) {
		config := mgr.Config{
			ServiceType:    windows.SERVICE_KERNEL_DRIVER,
			StartType:      windows.SERVICE_DEMAND_START,
			ErrorControl:   windows.SERVICE_ERROR_NORMAL,
			BinaryPathName: path,
			DisplayName:    serviceName,
		}
		if err := service.UpdateConfig(config); err != nil {
			return err
		}
		err = windows.StartService(service.Handle, 0, nil)
	}
	if errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return nil
	}
	if err != nil {
		return err
	}
	// The entry disappears once the driver stops, so nothing stays registered.
	_ = service.Delete()
	return nil
}

// isStaleEntry recognises an entry another program left behind when its folder
// was deleted.
func isStaleEntry(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) ||
		errors.Is(err, windows.ERROR_SERVICE_DISABLED)
}

func openOrCreateService(manager *mgr.Mgr, path string) (*mgr.Service, error) {
	if service, err := manager.OpenService(serviceName); err == nil {
		return service, nil
	}
	name, err := windows.UTF16PtrFromString(serviceName)
	if err != nil {
		return nil, err
	}
	image, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateService(manager.Handle, name, name, windows.SERVICE_ALL_ACCESS,
		windows.SERVICE_KERNEL_DRIVER, windows.SERVICE_DEMAND_START, windows.SERVICE_ERROR_NORMAL,
		image, nil, nil, nil, nil, nil)
	if errors.Is(err, windows.ERROR_SERVICE_EXISTS) {
		return manager.OpenService(serviceName)
	}
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: serviceName, Handle: handle}, nil
}
