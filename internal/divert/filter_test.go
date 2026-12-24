package divert

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const captureText = `!loopback and !impostor and (
	(inbound and tcp and tcp.Rst and tcp.SrcPort == 443) or
	(outbound and tcp and tcp.DstPort == 443 and tcp.PayloadLength != 0 and
		(tcp.Payload16[0] == 0x1603 or (tcp.Psh and tcp.Payload16[0] != 0x1703))) or
	(outbound and udp and udp.DstPort == 443 and udp.PayloadLength >= 1200 and udp.Payload[0] >= 0xC0 and udp.Payload[0] < 0xE0) or
	(outbound and udp and ((udp.DstPort >= 19294 and udp.DstPort < 19345) or (udp.DstPort >= 50000 and udp.DstPort < 50101)) and
		((udp.PayloadLength == 74 and udp.Payload32[0] == 0x00010046) or udp.Payload32[1] == 0x2112A442)))`

type objectReader struct {
	t *testing.T
	s string
}

func (r *objectReader) char() byte {
	if r.s == "" {
		r.t.Fatal("filter object ended early")
	}
	c := r.s[0]
	r.s = r.s[1:]
	return c
}

func (r *objectReader) number() uint32 {
	value := uint32(0)
	for {
		c := r.char()
		value <<= 5
		switch {
		case c >= '0' && c <= '9':
			value += uint32(c - '0')
		case c >= 'A' && c <= 'V':
			value += uint32(c-'A') + 10
		case c >= 'W' && c <= 'Z':
			return value + uint32(c-'W')
		case c >= 'a' && c <= 'z':
			return value + uint32(c-'a') + 4
		case c == '+':
			return value + 30
		case c == '=':
			return value + 31
		default:
			r.t.Fatalf("bad digit %q", c)
		}
	}
}

func (r *objectReader) label() uint32 {
	switch c := r.char(); c {
	case 'A':
		return accept
	case 'X':
		return reject
	case 'L':
		return r.number()
	default:
		r.t.Fatalf("bad label %q", c)
		return 0
	}
}

// The original DLL compiles the text form of the filter; ours must come out
// the same. Set GLIDE_WINDIVERT_DLL to the path of WinDivert.dll 2.2.
func TestCaptureFilterMatchesTheReferenceCompiler(t *testing.T) {
	path := os.Getenv("GLIDE_WINDIVERT_DLL")
	if path == "" {
		t.Skip("GLIDE_WINDIVERT_DLL is not set")
	}
	dll, err := windows.LoadDLL(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dll.Release()

	text := append([]byte(captureText), 0)
	object := make([]byte, 16*1024)
	var message *byte
	var position uint32
	ok, _, _ := dll.MustFindProc("WinDivertHelperCompileFilter").Call(
		uintptr(unsafe.Pointer(&text[0])), 0,
		uintptr(unsafe.Pointer(&object[0])), uintptr(len(object)),
		uintptr(unsafe.Pointer(&message)), uintptr(unsafe.Pointer(&position)))
	runtime.KeepAlive(text)
	if ok == 0 {
		t.Fatalf("reference compiler: %s at %d", windows.BytePtrToString(message), position)
	}

	encoded := windows.ByteSliceToString(object)
	r := &objectReader{t: t, s: strings.TrimPrefix(encoded, "@WinDiv_")}
	r.number()
	want := make([]instruction, r.number())
	for i := range want {
		if r.char() != '_' {
			t.Fatal("bad test separator")
		}
		ins := &want[i]
		ins.field = field(r.number())
		ins.test = r.number()
		r.number()
		ins.arg = r.number()
		if ins.field >= 71 && ins.field <= fieldUDPPayload32 {
			ins.index = r.number() - 0xFFFF
		}
		ins.success, ins.fail = r.label(), r.label()
	}

	got := compile(captureFilter())
	if len(got) != len(want) {
		t.Fatalf("got %d instructions, want %d\n got %+v\nwant %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("instruction %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCompiledFiltersOnlyJumpForward(t *testing.T) {
	program := compile(captureFilter())
	if len(program) == 0 || len(program) > maxFilter {
		t.Fatalf("%d instructions", len(program))
	}
	for i, ins := range program {
		for _, label := range []uint32{ins.success, ins.fail} {
			if label != accept && label != reject && (label <= uint32(i) || label >= uint32(len(program))) {
				t.Fatalf("instruction %d jumps to %d", i, label)
			}
		}
	}
	if len(encode(program)) != len(program)*filterSize {
		t.Fatal("encoded size is wrong")
	}
}
