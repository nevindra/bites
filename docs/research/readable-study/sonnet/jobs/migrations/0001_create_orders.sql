CREATE TABLE orders (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email      text NOT NULL,
    items      jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX orders_created_at_idx ON orders (created_at);

CREATE TABLE sent_mails (
    job_id  uuid PRIMARY KEY,
    sent_at timestamptz NOT NULL DEFAULT now()
);
