CREATE TABLE orders (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email      text        NOT NULL,
    lines      jsonb       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE daily_reports (
    day    date    PRIMARY KEY,
    orders integer NOT NULL,
    units  integer NOT NULL
);
