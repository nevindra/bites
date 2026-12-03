CREATE TABLE orders (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer   text NOT NULL,
    email      text NOT NULL,
    items      jsonb NOT NULL,
    created_at timestamptz NOT NULL
);
