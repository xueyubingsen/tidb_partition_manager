CREATE TABLE orders (
  id BIGINT NOT NULL,
  bdate DATE NOT NULL,
  name VARCHAR(20),
  PRIMARY KEY (id, bdate)
) ENGINE=InnoDB;
