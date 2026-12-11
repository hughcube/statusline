package agyspeed

import (
	"errors"
	"io"
)

var errInvalidProto = errors.New("agyspeed: invalid protobuf")

// genMetrics holds the timing and output counts decoded from one gen_metadata
// protobuf row (`CortexStepGeneratorMetadata`).
type genMetrics struct {
	OutputTokens int64
	TTFTMS       float64
	StreamingMS  float64
}

// protoStream wraps a blobReader with a byte limit so nested protobuf messages
// can be walked without buffering large prompt/history fields in memory.
type protoStream struct {
	br  *blobReader
	rem int64
}

func (s *protoStream) readByte() (byte, error) {
	if s.rem <= 0 {
		return 0, io.EOF
	}
	c, err := s.br.ReadByte()
	if err != nil {
		return 0, err
	}
	s.rem--
	return c, nil
}

func (s *protoStream) readVarint() (uint64, error) {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		c, err := s.readByte()
		if err != nil {
			return 0, err
		}
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return v, nil
		}
	}
	return 0, errInvalidProto
}

func (s *protoStream) skip(n int64) error {
	if n < 0 || n > s.rem {
		return errInvalidProto
	}
	if err := s.br.Skip(n); err != nil {
		return err
	}
	s.rem -= n
	return nil
}

func (s *protoStream) readBytes(n int64) ([]byte, error) {
	if n < 0 || n > s.rem || n > 64*1024 {
		return nil, errInvalidProto
	}
	buf := make([]byte, n)
	if err := s.br.ReadFull(buf); err != nil {
		return nil, err
	}
	s.rem -= n
	return buf, nil
}

func (s *protoStream) skipWire(wire uint64) error {
	switch wire {
	case 0: // varint
		_, err := s.readVarint()
		return err
	case 1: // 64-bit
		return s.skip(8)
	case 2: // length-delimited
		ln, err := s.readVarint()
		if err != nil {
			return err
		}
		return s.skip(int64(ln))
	case 5: // 32-bit
		return s.skip(4)
	default:
		return errInvalidProto
	}
}

// decodeGenMetrics streams a gen_metadata protobuf blob and extracts
// output_tokens, ttft_ms, and streaming_ms while skipping large prompt fields.
//
// Verified wire layout (Antigravity CLI 1.5.x / Desktop 2.31+):
//   - CortexStepGeneratorMetadata.chat_model = field 1 (message)
//   - ChatModelMetadata.usage               = field 4 (message) -> field 3 = output_tokens (varint)
//   - ChatModelMetadata.ttft                = field 11 (google.protobuf.Duration)
//   - ChatModelMetadata.streaming_duration  = field 12 (google.protobuf.Duration)
func decodeGenMetrics(br *blobReader, size int64) (genMetrics, bool) {
	top := &protoStream{br: br, rem: size}
	for top.rem > 0 {
		tag, err := top.readVarint()
		if err != nil {
			return genMetrics{}, false
		}
		field := tag >> 3
		wire := tag & 7
		if field == 0 {
			return genMetrics{}, false
		}
		if field == 1 && wire == 2 {
			ln, err := top.readVarint()
			if err != nil || ln > uint64(top.rem) {
				return genMetrics{}, false
			}
			chat := &protoStream{br: br, rem: int64(ln)}
			m, ok := decodeChatMetrics(chat)
			return m, ok
		}
		if err := top.skipWire(wire); err != nil {
			return genMetrics{}, false
		}
	}
	return genMetrics{}, false
}

func decodeChatMetrics(chat *protoStream) (genMetrics, bool) {
	var m genMetrics
	var haveUsage, haveTTFT, haveStream bool

	for chat.rem > 0 {
		tag, err := chat.readVarint()
		if err != nil {
			return m, haveUsage && haveStream
		}
		field := tag >> 3
		wire := tag & 7
		if field == 0 {
			return m, haveUsage && haveStream
		}

		switch {
		case field == 4 && wire == 2: // usage (~130 bytes)
			ln, err := chat.readVarint()
			if err != nil || ln > uint64(chat.rem) {
				return m, haveUsage && haveStream
			}
			if ln <= 4096 {
				b, err := chat.readBytes(int64(ln))
				if err != nil {
					return m, haveUsage && haveStream
				}
				if out, ok := decodeUsageOutput(b); ok {
					m.OutputTokens = out
					haveUsage = true
				}
			} else if err := chat.skip(int64(ln)); err != nil {
				return m, haveUsage && haveStream
			}

		case field == 11 && wire == 2: // ttft (google.protobuf.Duration, ~8 bytes)
			ln, err := chat.readVarint()
			if err != nil || ln > uint64(chat.rem) {
				return m, haveUsage && haveStream
			}
			if ln <= 64 {
				b, err := chat.readBytes(int64(ln))
				if err != nil {
					return m, haveUsage && haveStream
				}
				if ms, ok := decodeDurationMS(b); ok {
					m.TTFTMS = ms
					haveTTFT = true
				}
			} else if err := chat.skip(int64(ln)); err != nil {
				return m, haveUsage && haveStream
			}

		case field == 12 && wire == 2: // streaming_duration (google.protobuf.Duration, ~8 bytes)
			ln, err := chat.readVarint()
			if err != nil || ln > uint64(chat.rem) {
				return m, haveUsage && haveStream
			}
			if ln <= 64 {
				b, err := chat.readBytes(int64(ln))
				if err != nil {
					return m, haveUsage && haveStream
				}
				if ms, ok := decodeDurationMS(b); ok {
					m.StreamingMS = ms
					haveStream = true
				}
			} else if err := chat.skip(int64(ln)); err != nil {
				return m, haveUsage && haveStream
			}

		default:
			if err := chat.skipWire(wire); err != nil {
				return m, haveUsage && haveStream
			}
		}

		// Early stop as soon as we have all three target fields so we don't
		// read trailing metadata pages (e.g. 60+ KiB after field 12).
		if haveUsage && haveTTFT && haveStream {
			return m, true
		}
	}
	return m, haveUsage && haveStream
}

func decodeUsageOutput(b []byte) (int64, bool) {
	off := 0
	for off < len(b) {
		tag, n := readProtoVarintBuf(b[off:])
		if n == 0 {
			return 0, false
		}
		off += n
		field := tag >> 3
		wire := tag & 7
		if field == 3 && wire == 0 {
			v, vn := readProtoVarintBuf(b[off:])
			if vn == 0 {
				return 0, false
			}
			return int64(v), true
		}
		next, ok := skipProtoWireBuf(b, off, wire)
		if !ok {
			return 0, false
		}
		off = next
	}
	return 0, false
}

// decodeDurationMS parses a google.protobuf.Duration (field 1 = seconds, field 2 = nanos).
func decodeDurationMS(b []byte) (float64, bool) {
	if len(b) == 0 {
		// In proto3, a zero-valued Duration encodes as an empty message.
		return 0, true
	}
	var sec, nanos int64
	var seen bool
	off := 0
	for off < len(b) {
		tag, n := readProtoVarintBuf(b[off:])
		if n == 0 {
			return 0, false
		}
		off += n
		field := tag >> 3
		wire := tag & 7
		if wire == 0 && (field == 1 || field == 2) {
			v, vn := readProtoVarintBuf(b[off:])
			if vn == 0 {
				return 0, false
			}
			off += vn
			if field == 1 {
				sec = int64(v)
			} else {
				nanos = int64(v)
			}
			seen = true
			continue
		}
		next, ok := skipProtoWireBuf(b, off, wire)
		if !ok {
			return 0, false
		}
		off = next
	}
	if !seen {
		return 0, false
	}
	ms := float64(sec)*1000.0 + float64(nanos)/1e6
	if ms < 0 {
		return 0, false
	}
	return ms, true
}

func readProtoVarintBuf(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < 10 && i < len(b); i++ {
		c := b[i]
		v |= uint64(c&0x7f) << (7 * uint(i))
		if c&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

func skipProtoWireBuf(b []byte, off int, wire uint64) (int, bool) {
	switch wire {
	case 0:
		_, n := readProtoVarintBuf(b[off:])
		if n == 0 {
			return 0, false
		}
		return off + n, true
	case 1:
		if off+8 > len(b) {
			return 0, false
		}
		return off + 8, true
	case 2:
		ln, n := readProtoVarintBuf(b[off:])
		rem := len(b) - off - n
		if n == 0 || rem < 0 || ln > uint64(rem) {
			return 0, false
		}
		return off + n + int(ln), true
	case 5:
		if off+4 > len(b) {
			return 0, false
		}
		return off + 4, true
	default:
		return 0, false
	}
}
