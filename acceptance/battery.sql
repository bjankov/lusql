-- =====================================================================
-- lusql — SQL the engine must parse and execute for grade 5 (Track A)
--
-- The guide (lusql.html) has NO exhaustive list of required queries.
-- It defines:
--   * required statement TYPES per tier (§2 grading table),
--   * example SQL in the Part A test battery, which it calls
--     "illustrative", plus "Variations tested" written mostly as prose,
--   * a rule that YOU write and freeze the supported subset in a grammar
--     doc, with an explicit out-of-scope list (§10, §11).
-- This file is the union of all of that: every SQL statement the guide
-- contains, plus the minimal statements needed to cover each required
-- type and variation. Your grammar doc must accept at least this.
--
-- Source tags
--   [guide]            SQL text copied exactly from lusql.html
--   [guide, completed] a guide fragment ("...", "WHERE ...") completed
--                      with the minimum extra text
--   [derived]          written from a guide requirement given in prose
--   [§2]               required statement type with no guide example
--   [your subset]      guide says "if in your subset"; you chose it (D-03)
--   [recommended]      not demanded by the guide; cheap and expected
--
-- How to run
--   Script mode, top to bottom. Sections 1–7 must all SUCCEED.
--   Section 8 must each produce a clear error and the script continues.
--   Section 10 (Track A) needs separate processes: see the comments.
--   Expected results for these statements are in lusql-test-battery.sql.
--   The guide's own scripts carry trailing "--" comments, so script mode
--   must ignore "--" comments, as this file assumes.
-- =====================================================================


-- =====================================================================
-- 1. Fixture                                                    Pass
--    Types: INTEGER, TEXT. Multi-row INSERT ... VALUES (...),(...).
--    NULL literal.
-- =====================================================================
CREATE TABLE users (id INTEGER, name TEXT, age INTEGER, city_id INTEGER);   -- [guide]
CREATE TABLE cities (id INTEGER, name TEXT);                                -- [guide]
CREATE TABLE orders (id INTEGER, user_id INTEGER, total INTEGER);           -- [guide]
INSERT INTO users  VALUES (1,'Ada',30,10),(2,'Ben',NULL,10),(3,'Cy',40,20),(1000,'Zoe',30,NULL);  -- [guide]
INSERT INTO cities VALUES (10,'Zagreb'),(20,'Split'),(30,'Rijeka');         -- [guide]
INSERT INTO orders VALUES (1,1,50),(2,1,20),(3,3,99),(4,1000,5);            -- [guide]


-- =====================================================================
-- 2. DDL                                                        Pass
--    CREATE TABLE, ALTER TABLE ADD COLUMN, DROP TABLE.
--    Type BOOLEAN and literals TRUE / FALSE (§4: the tokenizer handles
--    "integer/string/boolean literals").
-- =====================================================================
CREATE TABLE t (a INTEGER, b TEXT);         -- [guide]
INSERT INTO t VALUES (1,'x');               -- [derived] a row inserted before the ALTER
ALTER TABLE t ADD COLUMN c BOOLEAN;         -- [guide]
SELECT * FROM t;                            -- [derived] old row reads c = NULL; column order a,b,c
INSERT INTO t VALUES (2,'y',TRUE);          -- [derived] boolean literal
INSERT INTO t VALUES (3,'z',FALSE);         -- [derived] boolean literal
SELECT * FROM t WHERE c = TRUE;             -- [derived] comparison on BOOLEAN
DROP TABLE t;                               -- [guide]
DROP TABLE IF EXISTS t;                     -- [your subset] guide: "DROP TABLE IF EXISTS → OK, no error, if in your subset"


-- =====================================================================
-- 3. Single-table SELECT                                        Pass
--    Projection (*, list, reordered), WHERE with = <> < <= > >= on
--    INTEGER and TEXT, AND / OR with precedence.
-- =====================================================================
SELECT * FROM users;                                    -- [guide, completed] "SELECT * → all columns, declared order"
SELECT age, name FROM users;                            -- [guide]
SELECT name, age FROM users WHERE age > 30;             -- [guide]

-- comparison operators on INTEGER
SELECT * FROM users WHERE age = 30;                     -- [guide, completed] "WHERE age = 30"
SELECT * FROM users WHERE age <> 30;                    -- [guide, completed] "WHERE age <> 30"
SELECT * FROM users WHERE age < 40;                     -- [derived]
SELECT * FROM users WHERE age <= 30;                    -- [derived]
SELECT * FROM users WHERE age >= 30;                    -- [guide] (also used in grade 4)

-- comparison operators on TEXT
SELECT * FROM users WHERE name = 'Ada';                 -- [derived] (same predicate as the guide's .plan example)
SELECT * FROM users WHERE name <> 'Ada';                -- [derived]
SELECT * FROM users WHERE name < 'Cy';                  -- [derived]
SELECT * FROM users WHERE name <= 'Cy';                 -- [derived]
SELECT * FROM users WHERE name > 'Cy';                  -- [derived]
SELECT * FROM users WHERE name >= 'Cy';                 -- [derived]

-- boolean logic and precedence
SELECT * FROM users WHERE age > 20 AND city_id = 10;    -- [guide, completed] "WHERE age > 20 AND city_id = 10"
SELECT * FROM users WHERE age > 35 OR city_id = 10;     -- [derived] guide: "... OR ..."
SELECT * FROM users WHERE age = 40 OR age = 30 AND city_id = 10;    -- [derived] "precedence respected": AND binds tighter
SELECT * FROM users WHERE (age = 40 OR age = 30) AND city_id = 10;  -- [recommended] parentheses override precedence

-- large value, empty result
SELECT * FROM users WHERE id = 1000;                    -- [guide] large id > 127 (no index yet)
SELECT * FROM users WHERE id = 999;                     -- [guide, completed] "WHERE id = 999 → 0 rows, no error"

-- in your subset (D-03)
SELECT * FROM users WHERE age IS NULL;                  -- [your subset] guide: "WHERE age IS NULL → {Ben} (if IS NULL in subset)"
SELECT * FROM users WHERE age IS NOT NULL;              -- [your subset]
SELECT * FROM users ORDER BY id;                        -- [your subset] guide suggests ORDER BY for deterministic output
SELECT name, age FROM users WHERE age IS NOT NULL ORDER BY age;     -- [your subset]
-- ASC / DESC and multi-column ORDER BY: decide in your grammar doc.


-- =====================================================================
-- 4. Joins                                                      grade 3
--    JOIN ... ON with an equality predicate, table aliases, qualified
--    column names, N-way joins, WHERE across joined tables.
--    (The guide only ever writes JOIN, never INNER JOIN or AS.)
-- =====================================================================
SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id;                      -- [guide]

SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
WHERE u.age > 20;                                       -- [guide, completed] "... WHERE u.age > 20"

SELECT users.name, cities.name FROM users
JOIN cities ON users.city_id = cities.id;               -- [derived] qualified projection without aliases

SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
WHERE c.name = 'Rijeka';                                -- [derived] no-match → 0 rows (inner, not outer)

SELECT name FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 30;
-- [guide, completed] the guide's §6 planner example, adapted to the
-- fixture: it writes o.uid, the fixture column is orders.user_id.
-- Also covers a bare column name that exists in only one joined table.

SELECT u.name, c.name, o.total FROM users u
JOIN cities c ON u.city_id = c.id
JOIN orders o ON o.user_id = u.id;                      -- [guide]

SELECT u.name, c.name, o.total FROM orders o
JOIN users u ON o.user_id = u.id
JOIN cities c ON u.city_id = c.id;                      -- [derived] reordered FROM/JOIN → same result set

SELECT u.name, c.name, o.total FROM users u
JOIN cities c ON u.city_id = c.id
JOIN orders o ON o.user_id = u.id
WHERE o.total > 30 AND c.name = 'Zagreb';               -- [derived] "three-table join with a WHERE across two tables"


-- =====================================================================
-- 5. Indexes and plan inspection                                grade 4
--    CREATE INDEX for two different structures; the planner must use
--    them; .plan shows the plan. The guide says your own CREATE INDEX
--    form is accepted ("Syntax accepts the submission's own CREATE
--    INDEX form"); these are the guide's example forms.
--    BETWEEN appears in the grade-4 variations, not marked optional.
-- =====================================================================
CREATE INDEX idx_users_id  ON users(id)   USING HASH;    -- [guide]
CREATE INDEX idx_users_age ON users(age)  USING BTREE;   -- [guide]

SELECT * FROM users WHERE id = 1000;                     -- [guide] hash lookup
SELECT * FROM users WHERE age >= 30;                     -- [guide] tree range
SELECT * FROM users WHERE age = 30;                      -- [guide, completed] tree equality, duplicate keys
SELECT * FROM users WHERE age BETWEEN 20 AND 40;         -- [guide, completed] "age >= 30 / BETWEEN 20 AND 40"
SELECT * FROM users WHERE id > 2;                        -- [derived] range on a hash-only column → falls back to a scan

.plan SELECT * FROM users WHERE id = 1000;               -- [guide]
.plan SELECT * FROM users WHERE name = 'Ada';            -- [guide]
.plan SELECT * FROM users WHERE age >= 30;               -- [derived] range on the tree index → IndexScan
.plan SELECT * FROM users WHERE id > 2;                  -- [derived] range on a hash-only column → SeqScan
.plan SELECT u.name, o.total FROM orders o
JOIN users u ON o.user_id = u.id;                        -- [derived] indexed join key used on the inner side


-- =====================================================================
-- 6. DML                                                        Pass
--    Runs with the indexes in place, so every write also maintains
--    them (the guide's index-sync requirement).
-- =====================================================================
INSERT INTO users VALUES (4,'Dee',22,20);   -- [guide]
UPDATE users SET age = 23 WHERE id = 4;     -- [guide]
DELETE FROM users WHERE id = 4;             -- [guide]
UPDATE users SET age = 50 WHERE id = 999;   -- [derived] "0 when nothing matches"
DELETE FROM users WHERE id = 999;           -- [derived] "0 when nothing matches"
INSERT INTO users VALUES (2,'x',NULL,10);   -- [guide, completed] "INSERT ... VALUES (2,'x',NULL,10)"; no primary key, so a second id 2 is allowed
UPDATE users SET age=30 WHERE id=1000;      -- [guide] no spaces around "=": the tokenizer must handle it
INSERT INTO users (id,name) VALUES (5,'Eve');   -- [guide] column-list insert; [your subset]
UPDATE orders SET total = 0;                -- [§2] UPDATE without WHERE (the guide only shows the WHERE form)
UPDATE users SET name = 'Zed', age = 31 WHERE id = 1000;    -- [recommended] several assignments in one SET
SELECT * FROM users WHERE id = 3;           -- [derived] follow-up reads after writes
SELECT * FROM users WHERE age = 31;         -- [derived] read via the tree index after an UPDATE moved the key
DELETE FROM users WHERE id = 3;             -- [derived] "delete a row then query its key"
SELECT * FROM users WHERE id = 3;           -- [derived] → not returned by either path


-- =====================================================================
-- 7. Edge cases that must succeed                               all tiers
-- =====================================================================
CREATE TABLE n (a INTEGER, b INTEGER);      -- [derived] "all-NULL column"
INSERT INTO n VALUES (1,NULL),(2,NULL);     -- [derived]
SELECT * FROM n WHERE b = 1;                -- [derived] → 0 rows
INSERT INTO cities VALUES (40,'L''Aquila'); -- [recommended] doubled quote inside a string literal
select name from cities where id = 40;      -- [recommended] keywords are case-insensitive


-- =====================================================================
-- 8. Statements that must be REJECTED with a clear error         all tiers
--    "Malformed SQL, unknown table/column, and type errors each produce
--    a distinct, clear message — the loop never crashes." The script
--    must print the error and continue with the next statement.
-- =====================================================================
CREATE TABLE t (a INTEGER, b TEXT);         -- [guide] succeeds (t was dropped in section 2)
CREATE TABLE t (a INTEGER, b TEXT);         -- [guide, completed] "CREATE TABLE t (...) twice" → table already exists
DROP TABLE t;                               -- [guide] succeeds
DROP TABLE nope;                            -- [guide] → no such table
CREATE TABLE t (a INTEGER, a TEXT);         -- [guide] → duplicate column
CREATE TABLE t (a FOO);                     -- [guide] → unsupported type
UPDATE users SET age='x' WHERE id=1;        -- [guide] → type error, zero rows changed
SELECT * FROM users WHERE age > 'hi';       -- [guide, completed] "WHERE age > 'hi'" → type error before scanning
SELECT name FROM users JOIN cities ON users.city_id = cities.id;    -- [guide, completed] "SELECT name FROM users JOIN cities ..." → ambiguous column
SELECT nope FROM users;                     -- [guide] → no such column: nope
SELECT * FROM nope;                         -- [derived] "unknown table" → no such table
SELET * FROM users;                         -- [guide] → parse error with position
INSERT INTO users VALUES (9,'Ivy');         -- [derived] wrong number of values
INSERT INTO users VALUES ('x','Ivy',20,10); -- [derived] wrong type


-- =====================================================================
-- 9. Last statements of the script                              all tiers
-- =====================================================================
DELETE FROM users;                          -- [guide] no WHERE: removes all rows, table still exists
SELECT * FROM users WHERE id = 1;           -- [guide] on an EMPTY table → 0 rows, no crash


-- =====================================================================
-- 10. Track A: persistence                                      grade 5
--     No new SQL. The same statements must work across restarts.
--     Each block is a separate process on the same data directory.
-- =====================================================================
-- ---- session 1 ------------------------------------------- [guide]
-- CREATE TABLE t (id INTEGER, v TEXT);
-- INSERT INTO t VALUES (1,'a'),(2,'b');
--   then KILL the process (not a clean exit)
-- ---- session 2 (fresh start, same data dir) -------------- [guide]
-- SELECT * FROM t;
--
-- ---- session 3 ------------------------------------------- [derived] indexes rebuilt on load
-- CREATE INDEX idx_t_id ON t(id) USING HASH;
--   then KILL the process
-- ---- session 4 -------------------------------------------
-- .plan SELECT * FROM t WHERE id = 2;
-- SELECT * FROM t WHERE id = 2;
--
-- ---- session 5 ------------------------------------------- [derived] reopen after a CLEAN shutdown (baseline)
-- INSERT INTO t VALUES (3,'c');
--   then exit normally
-- ---- session 6 -------------------------------------------
-- SELECT * FROM t;
--
-- Also required for Track A, through test hooks rather than SQL: a kill
-- between the row write and the catalog write; a tiny buffer pool with a
-- dataset many times larger; a small memory limit; observable hits,
-- misses and evictions in LRU order.


-- =====================================================================
-- NOT required by the guide — leave out unless you add it to your
-- grammar doc on purpose (guide §10: "the parser rejects everything
-- outside it with a clear error")
--   * Arithmetic (age + 1): appears only inside a bug example in the
--     guide; the tokenizer operator list is = < > <= >= <> only.
--   * NOT, LIKE, IN, aggregates, GROUP BY, HAVING, LIMIT, DISTINCT,
--     subqueries, LEFT/RIGHT/OUTER JOIN, CROSS JOIN.
--   * INNER JOIN keyword and AS for aliases: never used in the guide;
--     cheap to accept, your choice.
--   * PRIMARY KEY, NOT NULL, UNIQUE, DEFAULT constraints.
--   * DROP INDEX, multi-column indexes (D-39), transactions (D-42).
-- =====================================================================