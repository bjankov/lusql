## Round 1
Files: internal/value/value.go
Decisions: D-05 – tagged Value{Kind, I, S, B} with NULL as KindNull (the zero Kind, so Null() == Value{}); the single Compare lives here for every layer to reuse. D-04 – no coercion: non-NULL values of different kinds return *dberr.TypeError.
Design: mixed-kind path validates both kinds first (so Kind(99) vs NULL errors instead of hitting the NULLs-last rule), then applies NULLs-last, then TypeError. Same-kind path is one switch whose default rejects an invalid kind compared with itself, so no unreachable code. INTEGER uses explicit </> comparisons (no subtraction, no overflow); TEXT uses strings.Compare (byte order, returns exactly -1/0/1); BOOLEAN orders false before true. Each case reads only the field its Kind uses.
Untested internals:
- internal/value/value.go: Compare – error messages for unknown kinds and TypeError are plain fmt text (kind as a number, since Kind.String is Step 4); tests check only the error type/non-nil, not the wording.
- internal/value/value.go: Compare – unknown-kind error is a plain fmt error, not a D-46 typed kind; the step leaves this unspecified (it's a programming bug, not user input).
