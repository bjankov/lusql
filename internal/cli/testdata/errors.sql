-- One error of each kind; a ParseError with its position in this script.
CREATE TABLE t (a INTEGER, b TEXT);
INSERT INTO t VALUES (1, 'x'); SELET a FROM t;
SELECT * FROM nope;
INSERT INTO t VALUES ('y', 2);
SELECT a FROM t WHERE b = 1;
CREATE TABLE t (c INTEGER);
INSERT INTO t VALUES (1, 'x', 3);
CREATE INDEX t_a ON t(a) USING HASH;
.plan SELECT a, b FROM t WHERE a = 1 ORDER BY b DESC;
.plan SELECT zz FROM t;
SELECT a, b FROM t WHERE a = 1;
