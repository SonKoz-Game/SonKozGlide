// Package divert talks to the WinDivert 2.2 driver directly, without its DLL.
package divert

import "encoding/binary"

type field uint32

const (
	fieldInbound          field = 1
	fieldOutbound         field = 2
	fieldTCP              field = 8
	fieldUDP              field = 9
	fieldTCPSrcPort       field = 38
	fieldTCPDstPort       field = 39
	fieldTCPPsh           field = 45
	fieldTCPRst           field = 46
	fieldTCPPayloadLength field = 52
	fieldUDPDstPort       field = 54
	fieldUDPPayloadLength field = 57
	fieldLoopback         field = 58
	fieldImpostor         field = 59
	fieldTCPPayload16     field = 75
	fieldUDPPayload       field = 77
	fieldUDPPayload32     field = 79
)

const (
	testEQ  = 0
	testNEQ = 1
	testLT  = 2
	testGEQ = 5

	accept = 0x7FFE
	reject = 0x7FFF

	filterSize = 24
	maxFilter  = 256

	// Both directions, both IP versions.
	flagsEverything = 0x10 | 0x20 | 0x40 | 0x80
)

type instruction struct {
	field         field
	test          uint32
	arg, index    uint32
	success, fail uint32
}

// expr is a filter condition. emit appends the instructions that continue at
// yes or no. The driver only jumps forward, so programs grow from the end and
// labels count from there until they are resolved.
type expr interface {
	emit(program []instruction, yes, no uint32) ([]instruction, uint32)
}

type condition struct {
	field      field
	test       uint32
	arg, index uint32
}

func (c condition) emit(program []instruction, yes, no uint32) ([]instruction, uint32) {
	program = append(program, instruction{c.field, c.test, c.arg, c.index, yes, no})
	return program, uint32(len(program) - 1)
}

type all []expr

func (list all) emit(program []instruction, yes, no uint32) ([]instruction, uint32) {
	for i := len(list) - 1; i >= 0; i-- {
		program, yes = list[i].emit(program, yes, no)
	}
	return program, yes
}

type anyOf []expr

func (list anyOf) emit(program []instruction, yes, no uint32) ([]instruction, uint32) {
	for i := len(list) - 1; i >= 0; i-- {
		program, no = list[i].emit(program, yes, no)
	}
	return program, no
}

func is(f field) condition                        { return condition{field: f, test: testNEQ} }
func isNot(f field) condition                     { return condition{field: f, test: testEQ} }
func compare(f field, test, arg uint32) condition { return condition{field: f, test: test, arg: arg} }
func payload(f field, index, test, arg uint32) condition {
	return condition{field: f, test: test, arg: arg, index: index}
}

func between(f field, low, high uint32) expr {
	return all{compare(f, testGEQ, low), compare(f, testLT, high+1)}
}

// compile returns the program in execution order.
func compile(e expr) []instruction {
	program, _ := e.emit(nil, accept, reject)
	n := uint32(len(program))
	resolve := func(label uint32) uint32 {
		if label == accept || label == reject {
			return label
		}
		return n - 1 - label
	}
	out := make([]instruction, n)
	for i, ins := range program {
		ins.success, ins.fail = resolve(ins.success), resolve(ins.fail)
		out[n-1-uint32(i)] = ins
	}
	return out
}

func encode(program []instruction) []byte {
	out := make([]byte, 0, len(program)*filterSize)
	for _, ins := range program {
		out = binary.LittleEndian.AppendUint32(out, uint32(ins.field)|ins.test<<11|ins.success<<16)
		out = binary.LittleEndian.AppendUint32(out, ins.fail)
		out = binary.LittleEndian.AppendUint32(out, ins.arg)
		out = binary.LittleEndian.AppendUint32(out, ins.index)
		out = append(out, 0, 0, 0, 0, 0, 0, 0, 0)
	}
	return out
}

// captureFilter selects only packets that can open a connection. Downloads,
// voice and nearly all of an upload never leave the kernel.
//
// A ClientHello may span segments, so besides its first segment every pushed
// segment that is not application data has to be seen as well. Incoming resets
// show which sites are blocked.
func captureFilter() expr {
	return all{
		isNot(fieldLoopback),
		isNot(fieldImpostor),
		anyOf{
			all{
				is(fieldInbound),
				is(fieldTCP),
				is(fieldTCPRst),
				compare(fieldTCPSrcPort, testEQ, 443),
			},
			all{
				is(fieldOutbound),
				is(fieldTCP),
				compare(fieldTCPDstPort, testEQ, 443),
				compare(fieldTCPPayloadLength, testNEQ, 0),
				anyOf{
					payload(fieldTCPPayload16, 0, testEQ, 0x1603),
					all{is(fieldTCPPsh), payload(fieldTCPPayload16, 0, testNEQ, 0x1703)},
				},
			},
			all{
				is(fieldOutbound),
				is(fieldUDP),
				compare(fieldUDPDstPort, testEQ, 443),
				compare(fieldUDPPayloadLength, testGEQ, 1200),
				payload(fieldUDPPayload, 0, testGEQ, 0xC0),
				payload(fieldUDPPayload, 0, testLT, 0xE0),
			},
			all{
				is(fieldOutbound),
				is(fieldUDP),
				anyOf{between(fieldUDPDstPort, 19294, 19344), between(fieldUDPDstPort, 50000, 50100)},
				anyOf{
					all{compare(fieldUDPPayloadLength, testEQ, 74), payload(fieldUDPPayload32, 0, testEQ, 0x00010046)},
					payload(fieldUDPPayload32, 4, testEQ, 0x2112A442),
				},
			},
		},
	}
}
