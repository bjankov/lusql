-- Booleans, multi-byte TEXT, quotes, empty and trailing-space TEXT,
-- ALTER, UPDATE and DELETE counts, DROP TABLE.
CREATE TABLE places (id INTEGER, city TEXT, big BOOLEAN);
INSERT INTO places VALUES (1, 'Zürich', TRUE), (2, '日本', FALSE), (3, 'é', NULL), (4, 'L''Aquila', TRUE);
SELECT * FROM places ORDER BY id;
ALTER TABLE places ADD COLUMN note TEXT;
UPDATE places SET note = 'end ' WHERE id = 1;
UPDATE places SET note = '' WHERE id = 2;
UPDATE places SET big = FALSE WHERE id > 100;
SELECT id, note FROM places WHERE id = 1;
SELECT id, note FROM places WHERE id = 2;
SELECT note FROM places WHERE id = 3;
SELECT id FROM places WHERE big = TRUE ORDER BY id DESC;
DELETE FROM places WHERE big IS NULL;
DELETE FROM places WHERE id = 99;
UPDATE places SET big = TRUE, city = 'Nihon' WHERE big = FALSE;
SELECT city, big, id FROM places WHERE id = 2;
UPDATE places SET note = 'x' WHERE id < 5;
DELETE FROM places;
SELECT * FROM places;
DROP TABLE places;
DROP TABLE IF EXISTS places;
