package setup

import (
	"bytes"
	"encoding/binary"
	"unicode/utf16"
)

var (
	utf16LE = []byte{0xff, 0xfe}
	utf16BE = []byte{0xfe, 0xff}
)

// decodeText returns a profile's text and how to encode text the same way. Windows PowerShell's Out-File and some
// editors write profiles as UTF-16 with a byte order mark, which PowerShell keeps decoding as UTF-16, so a line
// appended as UTF-8 would not load. Anything else is used as is.
func decodeText(data []byte) (string, func(string) []byte) {
	for _, bom := range []struct {
		mark  []byte
		order interface {
			binary.ByteOrder
			binary.AppendByteOrder
		}
	}{{utf16LE, binary.LittleEndian}, {utf16BE, binary.BigEndian}} {
		if !bytes.HasPrefix(data, bom.mark) || len(data)%2 != 0 {
			continue
		}
		units := make([]uint16, 0, len(data)/2-1)
		for i := len(bom.mark); i < len(data); i += 2 {
			units = append(units, bom.order.Uint16(data[i:]))
		}
		order, mark := bom.order, bom.mark
		return string(utf16.Decode(units)), func(text string) []byte {
			out := bytes.Clone(mark)
			for _, unit := range utf16.Encode([]rune(text)) {
				out = order.AppendUint16(out, unit)
			}
			return out
		}
	}
	return string(data), func(text string) []byte { return []byte(text) }
}
