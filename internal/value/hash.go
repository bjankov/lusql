package value

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
)

// Hash returns a hash of v that agrees with Compare's equality: values that
// Compare as 0 hash equal (D-05). Only Kind and the field Kind uses are hashed,
// so unused fields and stray fields on NULL are ignored. Hashes are stable
// within one process only; they are never persisted (D-40). A Kind outside the
// defined constants yields an error.
func Hash(v Value) (uint64, error) {
	buf := []byte{byte(v.Kind)}
	switch v.Kind {
	case KindNull:
	case KindInt:
		buf = binary.LittleEndian.AppendUint64(buf, uint64(v.I))
	case KindText:
		buf = append(buf, v.S...)
	case KindBool:
		var b byte
		if v.B {
			b = 1
		}
		buf = append(buf, b)
	default:
		return 0, fmt.Errorf("hash: unhandled kind %d", v.Kind)
	}
	h := fnv.New64a()
	h.Write(buf)
	return h.Sum64(), nil
}
