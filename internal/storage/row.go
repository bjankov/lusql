// Package storage holds the on-disk representation of rows and, in later
// steps, pages.
package storage

import (
	"encoding/binary"
	"fmt"
	"math"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Row layout (D-21), little-endian throughout:
//
//	uint16           column count n
//	ceil(n/8) bytes  null bitmap, bit i%8 of byte i/8 set when column i is NULL
//	fixed fields     for each non-NULL column in order: INTEGER 8 bytes,
//	                 BOOLEAN 1 byte (0 or 1); TEXT columns have no fixed field
//	offset table     for each non-NULL TEXT column in order: uint32 end offset
//	                 of its bytes within the variable area
//	variable area    the TEXT bytes, concatenated in column order
//
// The encoding is self-delimiting: the last end offset fixes the total length.

// EncodeRow encodes row, whose values must match the column kinds cols, into
// a fresh byte slice. A NULL value is allowed in any column. A wrong number of
// values, an empty or over-long cols, or an undefined column kind yields a
// *dberr.ExecError; a non-NULL value of another kind yields a *dberr.TypeError.
func EncodeRow(cols []value.Kind, row []value.Value) ([]byte, error) {
	if len(cols) == 0 {
		return nil, &dberr.ExecError{Msg: "encode row: no columns"}
	}
	if len(cols) > math.MaxUint16 {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("encode row: %d columns exceeds %d", len(cols), math.MaxUint16)}
	}
	if len(row) != len(cols) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("encode row: %d values for %d columns", len(row), len(cols))}
	}
	if err := checkCols("encode row", cols); err != nil {
		return nil, err
	}

	n := len(cols)
	buf := make([]byte, 2+bitmapLen(n))
	binary.LittleEndian.PutUint16(buf, uint16(n))
	var offsets []byte
	var texts []byte
	for i, v := range row {
		if v.Kind == value.KindNull {
			buf[2+i/8] |= 1 << (i % 8)
			continue
		}
		if v.Kind != cols[i] {
			return nil, &dberr.TypeError{Msg: fmt.Sprintf("column %d is %s, got %s", i, cols[i], v.Kind)}
		}
		switch v.Kind {
		case value.KindInt:
			buf = binary.LittleEndian.AppendUint64(buf, uint64(v.I))
		case value.KindBool:
			b := byte(0)
			if v.B {
				b = 1
			}
			buf = append(buf, b)
		case value.KindText:
			texts = append(texts, v.S...)
			offsets = binary.LittleEndian.AppendUint32(offsets, uint32(len(texts)))
		default:
			return nil, fmt.Errorf("encode row: unhandled kind %v", v.Kind)
		}
	}
	buf = append(buf, offsets...)
	return append(buf, texts...), nil
}

// DecodeRow decodes data, produced by EncodeRow, using the column kinds cols.
// When the row stores fewer columns than cols, the missing trailing columns
// read as NULL (D-18). A row storing more columns than cols, or data that is
// not exactly one valid encoding, yields a *dberr.ExecError.
func DecodeRow(cols []value.Kind, data []byte) ([]value.Value, error) {
	if err := checkCols("decode row", cols); err != nil {
		return nil, err
	}
	if len(data) < 2 {
		return nil, truncated()
	}
	n := int(binary.LittleEndian.Uint16(data))
	if n > len(cols) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: row has %d columns, schema has %d", n, len(cols))}
	}
	pos := 2 + bitmapLen(n)
	if len(data) < pos {
		return nil, truncated()
	}
	bitmap := data[2:pos]

	out := make([]value.Value, len(cols))
	var textCols []int
	for i := 0; i < n; i++ {
		if bitmap[i/8]&(1<<(i%8)) != 0 {
			continue
		}
		switch cols[i] {
		case value.KindInt:
			if len(data)-pos < 8 {
				return nil, truncated()
			}
			out[i] = value.Int(int64(binary.LittleEndian.Uint64(data[pos:])))
			pos += 8
		case value.KindBool:
			if len(data)-pos < 1 {
				return nil, truncated()
			}
			out[i] = value.Bool(data[pos] != 0)
			pos++
		case value.KindText:
			textCols = append(textCols, i)
		default:
			return nil, fmt.Errorf("decode row: unhandled kind %v", cols[i])
		}
	}

	if len(data)-pos < 4*len(textCols) {
		return nil, truncated()
	}
	table := data[pos : pos+4*len(textCols)]
	varArea := data[pos+4*len(textCols):]
	start := 0
	for j, i := range textCols {
		end := int(binary.LittleEndian.Uint32(table[4*j:]))
		if end < start || end > len(varArea) {
			return nil, truncated()
		}
		out[i] = value.Text(string(varArea[start:end]))
		start = end
	}
	if start != len(varArea) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: %d trailing bytes", len(varArea)-start)}
	}
	return out, nil
}

// checkCols reports an error if any column kind is not a storable kind.
func checkCols(op string, cols []value.Kind) error {
	for i, k := range cols {
		switch k {
		case value.KindInt, value.KindText, value.KindBool:
		default:
			return &dberr.ExecError{Msg: fmt.Sprintf("%s: column %d has invalid kind %s", op, i, k)}
		}
	}
	return nil
}

// bitmapLen is the number of null-bitmap bytes for n columns.
func bitmapLen(n int) int {
	return (n + 7) / 8
}

func truncated() error {
	return &dberr.ExecError{Msg: "decode row: data truncated"}
}
