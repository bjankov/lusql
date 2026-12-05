// Package storage holds the on-page representation of table data.
package storage

import (
	"encoding/binary"
	"fmt"
	"math"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Row encoding (D-21), little-endian throughout:
//
//	count   uint16              number of stored columns (never 0)
//	bitmap  ceil(count/8) bytes bit i set = column i is NULL
//	fixed   per non-NULL column in order: INTEGER 8 bytes, BOOLEAN 1 byte,
//	        TEXT a uint32 end offset into the variable area (the offset table)
//	var     the TEXT bytes, concatenated in column order
//
// NULL columns occupy only their bitmap bit. Decoding pads columns beyond the
// stored count with NULL (D-18).

const (
	headerSize = 2
	intSize    = 8
	boolSize   = 1
	offsetSize = 4
)

// EncodeRow encodes row, whose values must match cols one to one. A non-NULL
// value whose kind differs from its column's yields a *dberr.TypeError; an
// empty or too long cols, or a length mismatch, yields a *dberr.ExecError.
func EncodeRow(cols []value.Kind, row []value.Value) ([]byte, error) {
	n := len(cols)
	if n == 0 {
		return nil, &dberr.ExecError{Msg: "encode row: no columns"}
	}
	if n > math.MaxUint16 {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("encode row: %d columns exceeds %d", n, math.MaxUint16)}
	}
	if len(row) != n {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("encode row: %d values for %d columns", len(row), n)}
	}
	bitmapSize := (n + 7) / 8
	fixedSize := 0
	varSize := 0
	for i, k := range cols {
		size, err := fieldSize(k)
		if err != nil {
			return nil, err
		}
		v := row[i]
		if v.Kind == value.KindNull {
			continue
		}
		if v.Kind != k {
			return nil, &dberr.TypeError{Msg: fmt.Sprintf("encode row: column %d has kind %d, value has kind %d", i, k, v.Kind)}
		}
		fixedSize += size
		if k == value.KindText {
			varSize += len(v.S)
		}
	}

	buf := make([]byte, headerSize+bitmapSize+fixedSize+varSize)
	binary.LittleEndian.PutUint16(buf, uint16(n))
	bitmap := buf[headerSize : headerSize+bitmapSize]
	pos := headerSize + bitmapSize
	varStart := pos + fixedSize
	end := 0
	for i, v := range row {
		switch v.Kind {
		case value.KindNull:
			bitmap[i/8] |= 1 << (i % 8)
		case value.KindInt:
			binary.LittleEndian.PutUint64(buf[pos:], uint64(v.I))
			pos += intSize
		case value.KindBool:
			if v.B {
				buf[pos] = 1
			}
			pos += boolSize
		case value.KindText:
			copy(buf[varStart+end:], v.S)
			end += len(v.S)
			binary.LittleEndian.PutUint32(buf[pos:], uint32(end))
			pos += offsetSize
		default:
			return nil, fmt.Errorf("encode row: unhandled kind %d", v.Kind)
		}
	}
	return buf, nil
}

// DecodeRow decodes data written by EncodeRow. cols may be longer than the
// stored column count; the missing trailing columns decode as NULL. Data that
// is truncated, has trailing bytes, stores 0 columns or more columns than cols
// yields a *dberr.ExecError.
func DecodeRow(cols []value.Kind, data []byte) ([]value.Value, error) {
	for _, k := range cols {
		if _, err := fieldSize(k); err != nil {
			return nil, err
		}
	}
	if len(data) < headerSize {
		return nil, corrupt("missing column count")
	}
	n := int(binary.LittleEndian.Uint16(data))
	if n == 0 {
		return nil, corrupt("column count is 0")
	}
	if n > len(cols) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: row has %d columns, schema has %d", n, len(cols))}
	}
	bitmapSize := (n + 7) / 8
	if len(data) < headerSize+bitmapSize {
		return nil, corrupt("truncated null bitmap")
	}
	bitmap := data[headerSize : headerSize+bitmapSize]

	fixedSize := 0
	for i, k := range cols[:n] {
		if bitmap[i/8]&(1<<(i%8)) == 0 {
			size, _ := fieldSize(k)
			fixedSize += size
		}
	}
	pos := headerSize + bitmapSize
	varStart := pos + fixedSize
	if len(data) < varStart {
		return nil, corrupt("truncated fields")
	}
	varData := data[varStart:]

	out := make([]value.Value, len(cols))
	start := 0
	for i, k := range cols[:n] {
		if bitmap[i/8]&(1<<(i%8)) != 0 {
			continue
		}
		switch k {
		case value.KindInt:
			out[i] = value.Int(int64(binary.LittleEndian.Uint64(data[pos:])))
			pos += intSize
		case value.KindBool:
			out[i] = value.Bool(data[pos] != 0)
			pos += boolSize
		case value.KindText:
			end := int(binary.LittleEndian.Uint32(data[pos:]))
			if end < start || end > len(varData) {
				return nil, corrupt("text offset out of range")
			}
			out[i] = value.Text(string(varData[start:end]))
			start = end
			pos += offsetSize
		default:
			return nil, fmt.Errorf("decode row: unhandled kind %d", k)
		}
	}
	if start != len(varData) {
		return nil, corrupt("unexpected trailing bytes")
	}
	return out, nil
}

// fieldSize returns the size of a column's entry in the fixed area, or an
// error if k is not a column kind.
func fieldSize(k value.Kind) (int, error) {
	switch k {
	case value.KindInt:
		return intSize, nil
	case value.KindBool:
		return boolSize, nil
	case value.KindText:
		return offsetSize, nil
	default:
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("row: invalid column kind %d", k)}
	}
}

func corrupt(msg string) error {
	return &dberr.ExecError{Msg: "decode row: corrupt data: " + msg}
}
