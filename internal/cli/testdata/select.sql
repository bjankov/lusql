-- Aligned tables, ORDER BY ASC and DESC, 0/1/several rows, and WHERE
-- under three-valued logic. Every query returns at most one row or uses an
-- ORDER BY with no ties among its rows.
CREATE TABLE users (id INTEGER, name TEXT, age INTEGER, city_id INTEGER);
INSERT INTO users VALUES (1,'Ada',30,10),(2,'Ben',NULL,10),(3,'Cy',40,20),(1000,'Zoe',30,NULL);
SELECT * FROM users ORDER BY id;
SELECT * FROM users ORDER BY id DESC;
SELECT name, age FROM users ORDER BY age DESC, id ASC;
SELECT name FROM users WHERE id = 3;
SELECT name FROM users WHERE id = 999;
-- NULL <> 30 is unknown, so Ben is not returned
SELECT name FROM users WHERE age <> 30;
-- Ben: unknown OR true = true; Zoe: false OR unknown = unknown
SELECT name FROM users WHERE age > 35 OR city_id = 10 ORDER BY id;
-- Zoe: true AND unknown = unknown; Ben: unknown AND true = unknown
SELECT name FROM users WHERE age = 30 AND city_id = 10;
SELECT name, age FROM users WHERE age IS NULL;
SELECT name FROM users WHERE city_id IS NOT NULL ORDER BY name DESC;
