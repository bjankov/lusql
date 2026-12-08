CREATE TABLE users (id INTEGER, name TEXT, age INTEGER, city_id INTEGER);   -- [guide]
CREATE TABLE cities (id INTEGER, name TEXT);                                -- [guide]
CREATE TABLE orders (id INTEGER, user_id INTEGER, total INTEGER);           -- [guide]
INSERT INTO users  VALUES (1,'Ada',30,10),(2,'Ben',NULL,10),(3,'Cy',40,20),(1000,'Zoe',30,NULL);  -- [guide]
INSERT INTO cities VALUES (10,'Zagreb'),(20,'Split'),(30,'Rijeka');         -- [guide]
INSERT INTO orders VALUES (1,1,50),(2,1,20),(3,3,99),(4,1000,5);            -- [guide]
-- Battery lines 112-139, each with an ORDER BY that leaves no ties.
SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
ORDER BY u.name;
SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
WHERE u.age > 20
ORDER BY u.name;
SELECT users.name, cities.name FROM users
JOIN cities ON users.city_id = cities.id
ORDER BY users.name;
SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
WHERE c.name = 'Rijeka'
ORDER BY u.name;
SELECT name FROM users u JOIN orders o ON u.id = o.user_id WHERE u.age > 30 ORDER BY name;
SELECT u.name, c.name, o.total FROM users u
JOIN cities c ON u.city_id = c.id
JOIN orders o ON o.user_id = u.id
ORDER BY o.total;
SELECT u.name, c.name, o.total FROM orders o
JOIN users u ON o.user_id = u.id
JOIN cities c ON u.city_id = c.id
ORDER BY o.total DESC;
SELECT u.name, c.name, o.total FROM users u
JOIN cities c ON u.city_id = c.id
JOIN orders o ON o.user_id = u.id
WHERE o.total > 30 AND c.name = 'Zagreb'
ORDER BY o.total;
-- SELECT * repeats column names; Ben's age is NULL.
SELECT * FROM users u JOIN cities c ON u.city_id = c.id ORDER BY u.id;
-- A self-join under two aliases.
SELECT a.name, b.name FROM users a JOIN users b ON a.age = b.age ORDER BY a.name, b.name DESC;
-- Join trees in .plan (users 4, cities 3, orders 4 rows).
.plan SELECT u.name, o.total FROM orders o
JOIN users u ON o.user_id = u.id;
.plan SELECT u.name, c.name, o.total FROM users u
JOIN cities c ON u.city_id = c.id
JOIN orders o ON o.user_id = u.id;
.plan SELECT u.name, o.total FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.total = c.id;
-- Errors.
SELECT name FROM users JOIN cities ON users.city_id = cities.id;
SELECT * FROM users u JOIN cities u ON TRUE;
SELECT * FROM users u JOIN cities c ON u.id;
SELECT * FROM users u JOIN cities c ON o.user_id = u.id JOIN orders o ON TRUE;
-- Joins with an empty table, on either side.
CREATE TABLE notes (id INTEGER, note TEXT);
SELECT u.name, n.note FROM users u JOIN notes n ON n.id = u.id ORDER BY u.name;
SELECT * FROM notes n JOIN users u ON TRUE;
-- More cities than users: cities goes outermost, the rows stay the same.
INSERT INTO cities VALUES (40,'Pula'),(50,'Zadar');
.plan SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id;
SELECT u.name, c.name FROM users u
JOIN cities c ON u.city_id = c.id
ORDER BY u.name;
-- A city with a NULL name: SELECT * whose header needs no padding, with a NULL.
INSERT INTO cities VALUES (60, NULL);
SELECT * FROM users u JOIN cities c ON c.id = 60 WHERE u.age = 40;
