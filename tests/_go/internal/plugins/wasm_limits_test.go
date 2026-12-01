package plugins

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestWASMPreflightRejectsMalformedStructures(t *testing.T) {
	importBody := append([]byte{1}, wasmName("env")...)
	importBody = append(importBody, wasmName("memory")...)
	importBody = append(importBody, 2, 0)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"truncated header", []byte{0, 97, 115}},
		{"wrong version", []byte{0, 97, 115, 109, 2, 0, 0, 0}},
		{"unknown section", wasmModule(section(13, nil))},
		{"duplicate section", wasmModule(section(1, []byte{0}), section(1, []byte{0}))},
		{"truncated section", wasmModule([]byte{1, 20, 0})},
		{"overflowed size", wasmModule([]byte{1, 0xff, 0xff, 0xff, 0xff, 0x10})},
		{"invalid function type", wasmModule(section(1, []byte{1, 0x61, 0, 0}))},
		{"invalid value type", wasmModule(section(1, []byte{1, 0x60, 1, 0x01, 0}))},
		{"ambient memory import", wasmModule(section(2, importBody))},
		{"unsupported table type", wasmModule(section(4, []byte{1, 0x6f, 0, 1}))},
		{"shared table flags", wasmModule(section(4, []byte{1, 0x70, 2, 1}))},
		{"table minimum over maximum", wasmModule(section(4, []byte{1, 0x70, 1, 2, 1}))},
		{"shared memory flags", wasmModule(section(5, []byte{1, 2, 1}))},
		{"invalid global mutability", wasmModule(section(6, []byte{1, 0x7f, 2, 0x41, 0, 0x0b}))},
		{"invalid global expression", wasmModule(section(6, []byte{1, 0x7f, 0, 0xff, 0x0b}))},
		{"unterminated global expression", wasmModule(section(6, []byte{1, 0x7f, 0, 0x41, 0, 0}))},
		{"invalid export kind", wasmModule(section(7, []byte{1, 1, 'x', 4, 0}))},
		{"invalid element flags", wasmModule(section(9, []byte{1, 8}))},
		{"invalid element kind", wasmModule(section(9, []byte{1, 1, 1, 0}))},
		{"invalid element reference type", wasmModule(section(9, []byte{1, 5, 0x6f, 0}))},
		{"invalid data flags", wasmModule(section(11, []byte{1, 3, 0}))},
		{"trailing section bytes", wasmModule(section(12, []byte{0, 1}))},
	} {
		t.Run(test.name, func(t *testing.T) {
			if out, err := boundModule(test.data); err == nil || out != nil {
				t.Fatal("malformed structure reached the runtime decoder")
			}
		})
	}
}

func TestWASMPreflightPreservesBoundedSectionsAndStripsMetadata(t *testing.T) {
	for _, expression := range [][]byte{
		{0x41, 0, 0x0b}, {0x42, 0, 0x0b}, {0x43, 0, 0, 0, 0, 0x0b}, {0x44, 0, 0, 0, 0, 0, 0, 0, 0, 0x0b},
		{0x23, 0, 0x0b}, {0xd2, 0, 0x0b}, {0xd0, 0x70, 0x0b},
	} {
		body := append([]byte{1, 0x7f, 0}, expression...)
		data := wasmModule(section(6, body))
		out, err := boundModule(data)
		if err != nil || !bytes.Equal(out, data) {
			t.Fatalf("bounded expression changed: %x %v", expression, err)
		}
	}
	for _, flags := range []byte{0, 1, 2, 3, 4, 5, 6, 7} {
		body := []byte{1, flags}
		if flags == 2 || flags == 6 {
			body = append(body, 0)
		}
		if flags == 0 || flags == 2 || flags == 4 || flags == 6 {
			body = append(body, 0x41, 0, 0x0b)
		}
		if flags >= 1 && flags <= 3 {
			body = append(body, 0)
		}
		if flags >= 5 {
			body = append(body, 0x70)
		}
		body = append(body, 1)
		if flags >= 4 {
			body = append(body, 0xd0, 0x70, 0x0b)
		} else {
			body = append(body, 0)
		}
		data := wasmModule(section(9, body))
		out, err := boundModule(data)
		if err != nil || !bytes.Equal(out, data) {
			t.Fatalf("bounded element segment %d changed: %v", flags, err)
		}
	}
	for _, flags := range []byte{0, 1, 2} {
		body := []byte{1, flags}
		if flags == 2 {
			body = append(body, 0)
		}
		if flags == 0 || flags == 2 {
			body = append(body, 0x41, 0, 0x0b)
		}
		body = append(body, 1, 'x')
		data := wasmModule(section(11, body))
		out, err := boundModule(data)
		if err != nil || !bytes.Equal(out, data) {
			t.Fatalf("bounded data segment %d changed: %v", flags, err)
		}
	}
	data := wasmModule(section(0, append(wasmName("name"), []byte("untrusted metadata")...)), section(12, []byte{0}))
	out, err := boundModule(data)
	if err != nil || !bytes.Equal(out, wasmModule(section(12, []byte{0}))) {
		t.Fatalf("metadata was not stripped: %x %v", out, err)
	}
}

func TestWASMU32EncodingAcceptsPaddingAndRejectsOverflow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  []byte
		value uint32
		valid bool
	}{
		{"zero", []byte{0}, 0, true},
		{"padded zero", []byte{0x80, 0x80, 0x80, 0x80, 0}, 0, true},
		{"largest u32", []byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0xffffffff, true},
		{"one bit overflow", []byte{0x80, 0x80, 0x80, 0x80, 0x10}, 0, false},
		{"six bytes", []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0}, 0, false},
		{"truncated", []byte{0x80}, 0, false},
		{"empty", nil, 0, false},
		{"u64 overflow", bytes.Repeat([]byte{0xff}, 11), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := wasmReader{data: append(bytes.Clone(tc.data), 0x55)}
			if !tc.valid && tc.name == "truncated" {
				r.data = tc.data
			}
			if tc.name == "empty" {
				r.data = nil
			}
			got := r.number()
			if r.failed == tc.valid || tc.valid && (got != tc.value || !bytes.Equal(r.data, []byte{0x55})) {
				t.Fatal("WASM u32 encoding violated width, padding, or cursor contract", got, r.failed, r.data)
			}
		})
	}
}

func TestWASMElementAggregateAndConstantExpressionBounds(t *testing.T) {
	for _, count := range []int{32768, 32769} {
		first := append([]byte{2, 1, 0}, []byte{0x80, 0x80, 0x01}...)
		first = append(first, make([]byte, 16384)...)
		second := count - 16384
		first = append(first, 1, 0)
		var size []byte
		size = binary.AppendUvarint(size, uint64(second))
		first = append(first, size...)
		first = append(first, make([]byte, second)...)
		_, err := boundModule(wasmModule(section(9, first)))
		if (err == nil) != (count == 32768) {
			t.Fatal("aggregate element bound changed", count, err)
		}
	}
	body := append([]byte{1, 0x7f, 0, 0x41}, bytes.Repeat([]byte{0x80}, 10)...)
	body = append(body, 0x0b)
	if _, err := boundModule(wasmModule(section(6, body))); err == nil {
		t.Fatal("unterminated constant integer accepted")
	}
}
