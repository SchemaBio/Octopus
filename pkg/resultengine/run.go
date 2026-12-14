package resultengine

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

const (
	spillRowMagic byte = 0x01

	spillTagNil        byte = 0
	spillTagBool       byte = 1
	spillTagInt64      byte = 2
	spillTagInt32      byte = 3
	spillTagFloat64    byte = 4
	spillTagFloat32    byte = 5
	spillTagString     byte = 6
	spillTagJSONNumber byte = 7
	spillTagJSONAny    byte = 8
)

// Spill records keep CSV bytes verbatim and encode full-row maps in a compact
// typed binary format (avoiding reflection-heavy json.Marshal on scalar columns).
// Ordinal-only entries (2-pass projected query) write zero row payload at all.
func writeEntry(w io.Writer, v sortEntry) error {
	var row []byte
	var err error
	if v.Row != nil {
		row, err = encodeRowBinary(v.Row)
		if err != nil {
			return err
		}
	}
	var header [30]byte
	if v.Key.Missing {
		header[0] = 1
	}
	if v.Key.Number != nil {
		header[1] = 1
		binary.LittleEndian.PutUint64(header[10:18], math.Float64bits(*v.Key.Number))
	}
	binary.LittleEndian.PutUint64(header[2:10], uint64(v.Ordinal))
	binary.LittleEndian.PutUint32(header[18:22], uint32(len(v.Key.Text)))
	binary.LittleEndian.PutUint32(header[22:26], uint32(len(v.CSV)))
	binary.LittleEndian.PutUint32(header[26:30], uint32(len(row)))
	if _, err = w.Write(header[:]); err != nil {
		return err
	}
	for _, b := range [][]byte{[]byte(v.Key.Text), []byte(v.CSV), row} {
		if len(b) == 0 {
			continue
		}
		if _, err = w.Write(b); err != nil {
			return err
		}
	}
	return nil
}

func readEntry(r io.Reader, v *sortEntry) error {
	var header [30]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	*v = sortEntry{Ordinal: int64(binary.LittleEndian.Uint64(header[2:10])), Key: sortKey{Missing: header[0] != 0}}
	if header[1] != 0 {
		v.Key.Number = numFloat(math.Float64frombits(binary.LittleEndian.Uint64(header[10:18])))
	}
	chunks := make([][]byte, 3)
	for i, offset := range []int{18, 22, 26} {
		size := binary.LittleEndian.Uint32(header[offset : offset+4])
		if size > 32<<20 {
			return fmt.Errorf("invalid spill record size")
		}
		if size == 0 {
			continue
		}
		chunks[i] = make([]byte, int(size))
		if _, err := io.ReadFull(r, chunks[i]); err != nil {
			return err
		}
	}
	v.Key.Text, v.CSV = string(chunks[0]), string(chunks[1])
	if len(chunks[2]) > 0 {
		decoded, err := decodeRowBinary(chunks[2])
		if err != nil {
			return err
		}
		v.Row = decoded
	}
	return nil
}

func encodeRowBinary(row map[string]interface{}) ([]byte, error) {
	buf := make([]byte, 0, 5+len(row)*24)
	buf = append(buf, spillRowMagic)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(row)))
	for k, val := range row {
		if len(k) > math.MaxUint16 {
			return nil, fmt.Errorf("spill column key too long")
		}
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(k)))
		buf = append(buf, k...)
		switch typed := val.(type) {
		case nil:
			buf = append(buf, spillTagNil)
		case bool:
			buf = append(buf, spillTagBool)
			if typed {
				buf = append(buf, 1)
			} else {
				buf = append(buf, 0)
			}
		case int64:
			buf = append(buf, spillTagInt64)
			buf = binary.LittleEndian.AppendUint64(buf, uint64(typed))
		case int:
			buf = append(buf, spillTagInt64)
			buf = binary.LittleEndian.AppendUint64(buf, uint64(typed))
		case int32:
			buf = append(buf, spillTagInt32)
			buf = binary.LittleEndian.AppendUint32(buf, uint32(typed))
		case float64:
			buf = append(buf, spillTagFloat64)
			buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(typed))
		case float32:
			buf = append(buf, spillTagFloat32)
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(typed))
		case string:
			buf = append(buf, spillTagString)
			buf = binary.LittleEndian.AppendUint32(buf, uint32(len(typed)))
			buf = append(buf, typed...)
		case json.Number:
			buf = append(buf, spillTagJSONNumber)
			buf = binary.LittleEndian.AppendUint32(buf, uint32(len(typed)))
			buf = append(buf, typed...)
		default:
			raw, err := json.Marshal(val)
			if err != nil {
				return nil, err
			}
			buf = append(buf, spillTagJSONAny)
			buf = binary.LittleEndian.AppendUint32(buf, uint32(len(raw)))
			buf = append(buf, raw...)
		}
	}
	return buf, nil
}

func decodeRowBinary(data []byte) (map[string]interface{}, error) {
	if len(data) < 5 || data[0] != spillRowMagic {
		return nil, fmt.Errorf("invalid binary spill row header")
	}
	count := int(binary.LittleEndian.Uint32(data[1:5]))
	if count < 0 || count > 1<<20 {
		return nil, fmt.Errorf("invalid binary spill field count")
	}
	pos := 5
	out := make(map[string]interface{}, count)
	for i := 0; i < count; i++ {
		if pos+2 > len(data) {
			return nil, io.ErrUnexpectedEOF
		}
		kLen := int(binary.LittleEndian.Uint16(data[pos : pos+2]))
		pos += 2
		if pos+kLen+1 > len(data) {
			return nil, io.ErrUnexpectedEOF
		}
		key := string(data[pos : pos+kLen])
		pos += kLen
		tag := data[pos]
		pos++
		switch tag {
		case spillTagNil:
			out[key] = nil
		case spillTagBool:
			if pos+1 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			out[key] = data[pos] != 0
			pos++
		case spillTagInt64:
			if pos+8 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			out[key] = int64(binary.LittleEndian.Uint64(data[pos : pos+8]))
			pos += 8
		case spillTagInt32:
			if pos+4 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			out[key] = int32(binary.LittleEndian.Uint32(data[pos : pos+4]))
			pos += 4
		case spillTagFloat64:
			if pos+8 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			out[key] = math.Float64frombits(binary.LittleEndian.Uint64(data[pos : pos+8]))
			pos += 8
		case spillTagFloat32:
			if pos+4 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			out[key] = math.Float32frombits(binary.LittleEndian.Uint32(data[pos : pos+4]))
			pos += 4
		case spillTagString, spillTagJSONNumber, spillTagJSONAny:
			if pos+4 > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			vLen := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
			pos += 4
			if vLen < 0 || pos+vLen > len(data) {
				return nil, io.ErrUnexpectedEOF
			}
			chunk := data[pos : pos+vLen]
			pos += vLen
			switch tag {
			case spillTagString:
				out[key] = string(chunk)
			case spillTagJSONNumber:
				out[key] = json.Number(chunk)
			case spillTagJSONAny:
				var anyVal interface{}
				dec := json.NewDecoder(bytes.NewReader(chunk))
				dec.UseNumber()
				if err := dec.Decode(&anyVal); err != nil {
					return nil, err
				}
				out[key] = anyVal
			}
		default:
			return nil, fmt.Errorf("unknown spill value tag %d", tag)
		}
	}
	return out, nil
}

func cloneRowMap(src map[string]interface{}) map[string]interface{} {
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func numFloat(v float64) *float64 { return &v }
