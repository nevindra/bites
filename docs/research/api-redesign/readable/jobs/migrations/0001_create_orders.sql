CREATE TABLE orders (
	id         bigserial   PRIMARY KEY,
	email      text        NOT NULL,
	items      jsonb       NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX orders_created_at ON orders (created_at);
