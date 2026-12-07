# lusql SQL grammar (frozen subset)

This document is lusql's supported SQL subset, which the guide (§10–11)
requires every submission to write down and freeze. The parser accepts exactly
what is described here. Everything else is rejected with a ParseError that
gives its line and column. It must never crash, guess, or silently ignore
anything.

Sources: DECISIONS.md (D-03, D-04, D-44, D-46), `acceptance/battery.sql`, and
the user's choices recorded in PLAN.md. Agents read this file but never edit
it: only the user changes the frozen subset.

---

## 1. Lexical rules

| Element | Rule |
|---|---|
| Whitespace | Spaces, tabs, `\r` and `\n` separate tokens. No whitespace is needed around operators: `age=30` is valid. |
| Comments | `--` up to the end of the line counts as whitespace. A `;` inside a comment doesn't end a statement. There are no block comments (`/* */`). |
| Keywords | Case-insensitive (`select` = `SELECT`). Keywords are reserved, so they can't be used as identifiers. |
| Identifiers | `[A-Za-z_][A-Za-z0-9_]*`, case-insensitive, **folded to lowercase** as in PostgreSQL. `Users`, `USERS` and `users` are the same name, and it's shown as `users`. There are no quoted identifiers (`"x"`). |
| Integer literals | An optional `-` immediately followed by one or more digits (`5`, `-5`; `- 5` is a ParseError). The `-` is part of the literal, not an operator. The value must lie in the signed 64-bit range from -9223372036854775808 to 9223372036854775807, both included; otherwise it's a ParseError. `--5` starts a comment, not a literal. |
| String literals | `'…'`. A doubled `''` stands for one quote (`'L''Aquila'` → `L'Aquila`). There are no other escapes. Strings may contain `;`, `--` and newlines. An unterminated string is a ParseError. |
| Boolean literals | `TRUE` and `FALSE`, case-insensitive. |
| NULL literal | `NULL`, case-insensitive. |
| Operators | `=`  `<>`  `<`  `<=`  `>`  `>=`. Nothing else: `!=` and arithmetic are rejected. |
| Punctuation | `(`  `)`  `,`  `.`  `*`  `;` |

## 2. Statements

Notation: `[x]` means optional, `{x}` means zero or more, `|` means one of
the alternatives. Keywords are in capitals.

```
script        = { statement ";" } ;

statement     = create_table | drop_table | alter_table | create_index
              | insert | update | delete | select | meta ;

create_table  = CREATE TABLE ident "(" column_def { "," column_def } ")" ;
column_def    = ident type ;
type          = INTEGER | BIGINT | TEXT | VARCHAR [ "(" digits ")" ] | BOOLEAN | ident ;
                -- BIGINT = INTEGER and VARCHAR = TEXT (D-04)
                -- the VARCHAR length is accepted and ignored: no limit is enforced
                -- any other name parses; the binder rejects it with a TypeError (§4)

drop_table    = DROP TABLE [ IF EXISTS ] ident ;
alter_table   = ALTER TABLE ident ADD COLUMN column_def ;
create_index  = CREATE INDEX ident ON ident "(" ident ")" USING ( HASH | BTREE ) ;

insert        = INSERT INTO ident [ "(" ident { "," ident } ")" ]
                VALUES row { "," row } ;
row           = "(" literal { "," literal } ")" ;

update        = UPDATE ident SET assignment { "," assignment } [ WHERE expr ] ;
assignment    = ident "=" literal ;

delete        = DELETE FROM ident [ WHERE expr ] ;

select        = SELECT select_list FROM table_ref { join }
                [ WHERE expr ]
                [ ORDER BY order_item { "," order_item } ] ;
select_list   = "*" | column_ref { "," column_ref } ;
table_ref     = ident [ ident ] ;                -- optional alias, never AS
join          = JOIN table_ref ON expr ;         -- inner join only
order_item    = column_ref [ ASC | DESC ] ;

meta          = ".plan" select | ".exit" ;

expr          = and_expr { OR and_expr } ;
and_expr      = predicate { AND predicate } ;
predicate     = operand [ cmp_op operand
                        | IS [ NOT ] NULL
                        | BETWEEN operand AND operand ] ;
operand       = column_ref | literal | "(" expr ")" ;
cmp_op        = "=" | "<>" | "<" | "<=" | ">" | ">=" ;
column_ref    = ident [ "." ident ] ;            -- column, or table/alias . column
literal       = integer | string | TRUE | FALSE | NULL ;
```

Precedence, from loosest to tightest: `OR`, then `AND`, then comparison,
`IS [NOT] NULL` and `BETWEEN`. Parentheses override it.
`a = 40 OR a = 30 AND b = 10` means `a = 40 OR (a = 30 AND b = 10)`. The parser
uses Pratt parsing (D-06); the EBNF only describes what it accepts.

Statement boundaries (D-44): every statement, including meta-commands, ends
with `;` and may span several lines. If anything other than whitespace or
comments follows the last `;`, it's a ParseError (unterminated statement).
EOF ends the CLI normally, as `.exit;` does.

## 3. Meaning

- **Types (D-04).** INTEGER (64-bit), TEXT and BOOLEAN. There is no
  coercion: comparing or assigning values of different types is a TypeError.
  NULL is compatible with every type.
- **Type checks happen before execution.** `WHERE age > 'hi'` is a TypeError
  even on an empty table. The WHERE and ON expressions must be BOOLEAN; a
  BOOLEAN column on its own is allowed.
- **Three-valued logic.** Any comparison involving NULL is UNKNOWN. This
  includes `NULL = NULL`, and `age = NULL` is valid but never TRUE. A row
  passes WHERE or ON only if the result is TRUE.
  `UNKNOWN AND FALSE = FALSE` and `UNKNOWN OR TRUE = TRUE`.
- **BETWEEN.** `x BETWEEN a AND b` means `x >= a AND x <= b`, including both
  ends and including its NULL behaviour.
- **IS [NOT] NULL** is always TRUE or FALSE, never UNKNOWN.
- **Ordering.** TEXT compares byte by byte, and FALSE comes before TRUE.
  `ORDER BY … ASC` (the default) puts NULLs **last**, and `DESC` puts NULLs
  **first**, as in PostgreSQL. Rows that tie on every ORDER BY column may come
  in any order. Without ORDER BY, row order is unspecified (D-45).
- **SELECT \*** returns all columns in declared order. With joins, it returns
  each table's columns in FROM/JOIN order.
- **Column resolution.** A bare column that exists in more than one joined
  table is ambiguous, which is a BindError. Once a table has an alias, only
  the alias qualifies its columns.
- **INSERT.** Without a column list, each row must give exactly one value per
  column. With a column list, columns that aren't listed get NULL, and naming
  a column twice is a BindError. There are no constraints, so duplicate rows
  are allowed.
- **UPDATE and DELETE counts** are the rows **matched** by WHERE, as in
  PostgreSQL, even when an UPDATE leaves a value unchanged. Without WHERE,
  every row matches.
- **Atomicity (D-09, D-42).** Every statement is atomic. An error part-way
  through changes nothing.
- **ALTER TABLE ADD COLUMN (D-18).** Existing rows read the new column as
  NULL.
- **DROP TABLE IF EXISTS** on a missing table is OK and isn't an error.

## 4. Errors (D-46)

Every error prints and the script continues with the next statement. Each
message starts with its kind's prefix.

| Situation | Kind |
|---|---|
| Anything outside this grammar, bad tokens, an unterminated string or statement, an integer that overflows | ParseError (`parse error at L:C: …`) |
| Unknown table or column, ambiguous column, a column named twice in an INSERT list or in an UPDATE's SET | BindError |
| Wrong number of values in an INSERT row | BindError |
| Unknown type name, a type mismatch in a comparison, an INSERT or an UPDATE, a non-BOOLEAN WHERE or ON | TypeError |
| Table already exists, duplicate column in CREATE TABLE, index already exists | ExecError |

## 5. Out of scope (rejected with a ParseError)

- `INNER JOIN`, `AS` (for tables or columns), comma joins (`FROM a, b`),
  `LEFT`/`RIGHT`/`FULL`/`OUTER`/`CROSS JOIN`
- `NOT` (except in `IS NOT NULL`), `LIKE`, `IN`, `!=`, arithmetic (`+ - * /`)
- Aggregates, `GROUP BY`, `HAVING`, `DISTINCT`, `LIMIT`, `OFFSET`, subqueries,
  `INSERT … SELECT`
- Expressions or literals in the SELECT list, `t.*`, `SELECT` without `FROM`
- Expressions in `SET` or `VALUES` other than a literal
- `PRIMARY KEY`, `NOT NULL`, `UNIQUE`, `DEFAULT`, `CHECK`
- `DROP INDEX`, multi-column indexes (D-39), `CREATE INDEX` without `USING`
- `ALTER TABLE` other than `ADD COLUMN`
- Transactions: `BEGIN`, `COMMIT`, `ROLLBACK` (D-42)
- Types other than those in §2, quoted identifiers, block comments, escape
  sequences other than `''`
