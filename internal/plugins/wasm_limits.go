package plugins

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Wazero validates the WebAssembly program itself. This preflight additionally
// bounds counts before its decoder allocates, including tiny encodings of huge
// local vectors and tables (which aren't covered by the linear-memory limit).
// Limitless function tables receive an explicit maximum of 32768 entries.
func boundModule(data []byte) ([]byte, error) {
	bad := errors.New("plugin exceeds the supported WASM structure limits")
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0, 97, 115, 109, 1, 0, 0, 0}) {
		return nil, bad
	}
	out := bytes.Clone(data[:8])
	r := wasmReader{data: data[8:]}
	seen := map[byte]bool{}
	for len(r.data) > 0 {
		id := r.byte()
		size := r.number()
		body := r.take(size)
		if r.failed || id > 12 || id != 0 && seen[id] {
			return nil, bad
		}
		seen[id] = true
		s := wasmReader{data: body}
		switch id {
		case 0:
			s.name(len(body))
			s.take(uint32(len(s.data)))
		case 1:
			for n := s.count(8192); n > 0 && !s.failed; n-- {
				if s.byte() != 0x60 {
					s.failed = true
				}
				for i := 0; i < 2; i++ {
					for k := s.count(32); k > 0 && !s.failed; k-- {
						s.valueType()
					}
				}
			}
		case 2:
			for n := s.count(64); n > 0 && !s.failed; n-- {
				s.name(128)
				s.name(128)
				if s.byte() != 0 {
					s.failed = true
				}
				s.number()
			}
		case 3:
			for n := s.count(8192); n > 0 && !s.failed; n-- {
				s.number()
			}
		case 4:
			count := s.count(1)
			replacement := []byte{byte(count)}
			for n := count; n > 0 && !s.failed; n-- {
				if s.byte() != 0x70 {
					s.failed = true
				}
				flags := s.byte()
				minimum := s.count(32768)
				maximum := uint32(32768)
				if flags == 1 {
					maximum = s.count(32768)
				} else if flags != 0 {
					s.failed = true
				}
				if minimum > maximum {
					s.failed = true
				}
				replacement = append(replacement, 0x70, 1)
				replacement = binary.AppendUvarint(replacement, uint64(minimum))
				replacement = binary.AppendUvarint(replacement, uint64(maximum))
			}
			body = replacement
		case 5:
			for n := s.count(1); n > 0 && !s.failed; n-- {
				flags := s.byte()
				s.count(1024)
				if flags == 1 {
					s.count(1024)
				} else if flags != 0 {
					s.failed = true
				}
			}
		case 6:
			for n := s.count(256); n > 0 && !s.failed; n-- {
				s.valueType()
				if s.byte() > 1 {
					s.failed = true
				}
				s.expression()
			}
		case 7:
			for n := s.count(256); n > 0 && !s.failed; n-- {
				s.name(128)
				if s.byte() > 3 {
					s.failed = true
				}
				s.number()
			}
		case 8:
			s.number()
		case 9:
			total := uint32(0)
			for n := s.count(128); n > 0 && !s.failed; n-- {
				flags := s.number()
				if flags > 7 {
					s.failed = true
					break
				}
				if flags == 2 || flags == 6 {
					s.number()
				}
				if flags == 0 || flags == 2 || flags == 4 || flags == 6 {
					s.expression()
				}
				if flags == 1 || flags == 2 || flags == 3 {
					if s.byte() != 0 {
						s.failed = true
					}
				}
				if flags >= 5 {
					if s.byte() != 0x70 {
						s.failed = true
					}
				}
				count := s.count(32768)
				total += count
				if total > 32768 {
					s.failed = true
				}
				for k := count; k > 0 && !s.failed; k-- {
					if flags >= 4 {
						s.expression()
					} else {
						s.number()
					}
				}
			}
		case 10:
			total := uint64(0)
			for n := s.count(8192); n > 0 && !s.failed; n-- {
				function := wasmReader{data: s.take(s.count(64 * 1024))}
				locals := uint64(0)
				for k := function.count(256); k > 0 && !function.failed; k-- {
					locals += uint64(function.number())
					function.valueType()
				}
				total += locals
				if function.failed || locals > 4096 || total > 262144 {
					s.failed = true
				}
			}
		case 11:
			for n := s.count(65536); n > 0 && !s.failed; n-- {
				flags := s.number()
				if flags == 2 {
					s.number()
				}
				if flags == 0 || flags == 2 {
					s.expression()
				} else if flags != 1 {
					s.failed = true
				}
				s.take(s.number())
			}
		case 12:
			s.count(65536)
		}
		if s.failed || len(s.data) != 0 {
			return nil, bad
		}
		// Custom sections cannot affect execution. Strip debug/name metadata so
		// untrusted embedded vectors never reach a separate metadata decoder.
		if id == 0 {
			continue
		}
		out = append(out, id)
		out = binary.AppendUvarint(out, uint64(len(body)))
		out = append(out, body...)
	}
	return out, nil
}

type wasmReader struct {
	data   []byte
	failed bool
}

func (r *wasmReader) take(n uint32) []byte {
	if uint64(n) > uint64(len(r.data)) {
		r.failed = true
		r.data = nil
		return nil
	}
	data := r.data[:n]
	r.data = r.data[n:]
	return data
}
func (r *wasmReader) byte() byte {
	data := r.take(1)
	if len(data) == 0 {
		return 0
	}
	return data[0]
}
func (r *wasmReader) number() uint32 {
	value, size := binary.Uvarint(r.data)
	// WASM u32 uses unsigned LEB128 with at most five bytes. Padded encodings
	// are allowed, but unused high bits and six-byte encodings are not.
	if size <= 0 || size > 5 || value > 0xffffffff {
		r.failed = true
		return 0
	}
	r.data = r.data[size:]
	return uint32(value)
}
func (r *wasmReader) count(maximum uint32) uint32 {
	n := r.number()
	if n > maximum {
		r.failed = true
		return 0
	}
	return n
}
func (r *wasmReader) name(maximum int) {
	n := r.number()
	if uint64(n) > uint64(maximum) {
		r.failed = true
		return
	}
	r.take(n)
}
func (r *wasmReader) valueType() {
	switch r.byte() {
	case 0x7f, 0x7e, 0x7d, 0x7c, 0x7b, 0x70, 0x6f:
	default:
		r.failed = true
	}
}
func (r *wasmReader) expression() {
	switch r.byte() {
	case 0x41, 0x42:
		for i := 0; i < 10; i++ {
			if r.byte() < 128 {
				break
			}
			if i == 9 {
				r.failed = true
			}
		}
	case 0x43:
		r.take(4)
	case 0x44:
		r.take(8)
	case 0x23, 0xd2:
		r.number()
	case 0xd0:
		r.valueType()
	default:
		r.failed = true
	}
	if r.byte() != 0x0b {
		r.failed = true
	}
}
