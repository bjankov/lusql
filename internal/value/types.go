package value

import (
	"fmt"
	"strings"

	"lusql/internal/dberr"
)

// typeNames is the closed set of SQL type names from D-04, canonical names
// first, then their aliases.
var typeNames = []struct {
	name string
	kind Kind
}{
	{"INTEGER", KindInt},
	{"TEXT", KindText},
	{"BOOLEAN", KindBool},
	{"BIGINT", KindInt},
	{"VARCHAR", KindText},
}

// ParseType maps a SQL type name (D-04) to its Kind, ignoring letter case.
// The name must match exactly otherwise: no surrounding spaces, no length
// suffix. Any other name yields a *dberr.TypeError naming it.
func ParseType(name string) (Kind, error) {
	for _, t := range typeNames {
		if strings.EqualFold(name, t.name) {
			return t.kind, nil
		}
	}
	return KindNull, &dberr.TypeError{Msg: fmt.Sprintf("unknown type \"%s\"", name)}
}

// String returns the SQL name of k, or "Kind(n)" for an undefined kind.
func (k Kind) String() string {
	switch k {
	case KindNull:
		return "NULL"
	case KindInt:
		return "INTEGER"
	case KindText:
		return "TEXT"
	case KindBool:
		return "BOOLEAN"
	default:
		return fmt.Sprintf("Kind(%d)", int(k))
	}
}
