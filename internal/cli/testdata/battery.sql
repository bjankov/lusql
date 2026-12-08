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
SELECT * FROM users ORDER BY id;                                    -- [guide, completed] "SELECT * → all columns, declared order"
SELECT age, name FROM users ORDER BY id;                            -- [guide]
SELECT name, age FROM users WHERE age > 30;             -- [guide]

-- comparison operators on INTEGER
SELECT * FROM users WHERE age = 30 ORDER BY id;                     -- [guide, completed] "WHERE age = 30"
SELECT * FROM users WHERE age <> 30;                    -- [guide, completed] "WHERE age <> 30"
SELECT * FROM users WHERE age < 40 ORDER BY id;                     -- [derived]
SELECT * FROM users WHERE age <= 30 ORDER BY id;                    -- [derived]
SELECT * FROM users WHERE age >= 30 ORDER BY id;                    -- [guide] (also used in grade 4)

-- comparison operators on TEXT
SELECT * FROM users WHERE name = 'Ada';                 -- [derived] (same predicate as the guide's .plan example)
SELECT * FROM users WHERE name <> 'Ada' ORDER BY id;                -- [derived]
SELECT * FROM users WHERE name < 'Cy' ORDER BY id;                  -- [derived]
SELECT * FROM users WHERE name <= 'Cy' ORDER BY id;                 -- [derived]
SELECT * FROM users WHERE name > 'Cy';                  -- [derived]
SELECT * FROM users WHERE name >= 'Cy' ORDER BY id;                 -- [derived]

-- boolean logic and precedence
SELECT * FROM users WHERE age > 20 AND city_id = 10;    -- [guide, completed] "WHERE age > 20 AND city_id = 10"
SELECT * FROM users WHERE age > 35 OR city_id = 10 ORDER BY id;     -- [derived] guide: "... OR ..."
SELECT * FROM users WHERE age = 40 OR age = 30 AND city_id = 10 ORDER BY id;    -- [derived] "precedence respected": AND binds tighter
SELECT * FROM users WHERE (age = 40 OR age = 30) AND city_id = 10;  -- [recommended] parentheses override precedence

-- large value, empty result
SELECT * FROM users WHERE id = 1000;                    -- [guide] large id > 127 (no index yet)
SELECT * FROM users WHERE id = 999;                     -- [guide, completed] "WHERE id = 999 → 0 rows, no error"

-- in your subset (D-03)
SELECT * FROM users WHERE age IS NULL;                  -- [your subset] guide: "WHERE age IS NULL → {Ben} (if IS NULL in subset)"
SELECT * FROM users WHERE age IS NOT NULL ORDER BY id;              -- [your subset]
SELECT * FROM users ORDER BY id;                        -- [your subset] guide suggests ORDER BY for deterministic output
SELECT name, age FROM users WHERE age IS NOT NULL ORDER BY age, id;     -- [your subset]
-- ASC / DESC and multi-column ORDER BY: decide in your grammar doc.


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
