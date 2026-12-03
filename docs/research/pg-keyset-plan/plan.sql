-- The plans of the statements modules/pg builds for a Feed and a Page (ADR 0099), on 200,000 rows.
-- Run: docker exec -i bites-pg psql -U postgres -q < docs/research/pg-keyset-plan/plan.sql
-- Taken 2026-12-03 on the working tree of commit 629e8f3 with modules/pg added: AMD Ryzen 7 9700X,
-- Linux, PostgreSQL 18.7 in Docker (postgres:18, settings as shipped). The output is recorded at
-- the end of this file.
DROP SCHEMA IF EXISTS keyset_probe CASCADE;
CREATE SCHEMA keyset_probe;
SET search_path = keyset_probe;
CREATE TABLE orders (id bigserial PRIMARY KEY, user_id bigint NOT NULL, total bigint NOT NULL, note text, created_at timestamptz NOT NULL DEFAULT now());
CREATE INDEX orders_user_created ON orders (user_id, created_at, id);
INSERT INTO orders (user_id, total, created_at) SELECT g % 1000, g, timestamptz '2026-01-01' + (g * interval '1 minute') FROM generate_series(1, 200000) g;
ANALYZE orders;
PREPARE first_page(bigint, bigint) AS SELECT * FROM (
SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1
) AS q ORDER BY q."created_at" DESC, q."id" DESC LIMIT $2;
PREPARE after_page(bigint, timestamptz, bigint, bigint) AS SELECT * FROM (
SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1
) AS q WHERE (q."created_at", q."id") < ($2, $3) ORDER BY q."created_at" DESC, q."id" DESC LIMIT $4;
PREPARE paged(bigint, bigint, bigint) AS SELECT q.*, count(*) OVER () AS bites_total FROM (
SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1
) AS q ORDER BY q."id" ASC LIMIT $2 OFFSET $3;
SET plan_cache_mode = force_generic_plan;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) EXECUTE first_page(7, 51);
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) EXECUTE after_page(7, '2026-03-01', 100000, 51);
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) EXECUTE paged(7, 50, 100);
SET plan_cache_mode = force_custom_plan;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) EXECUTE after_page(7, '2026-03-01', 100000, 51);
DROP SCHEMA keyset_probe CASCADE;

-- Recorded output (2026-12-03), trimmed to the plan nodes:
--
-- first_page, generic plan:
--  Limit (actual rows=51.00 loops=1)
--    Buffers: shared hit=54
--    ->  Index Scan Backward using orders_user_created on orders (actual rows=51.00 loops=1)
--          Index Cond: (user_id = $1)
--
-- after_page, generic plan:
--  Limit (actual rows=51.00 loops=1)
--    Buffers: shared hit=55
--    ->  Index Scan Backward using orders_user_created on orders (actual rows=51.00 loops=1)
--          Index Cond: ((user_id = $1) AND (ROW(created_at, id) < ROW($2, $3)))
--
-- paged (50 at offset 100), generic plan:
--  Limit (actual rows=50.00 loops=1)
--    Buffers: shared hit=204
--    ->  Sort (actual rows=150.00 loops=1)
--          Sort Key: orders.id
--          ->  WindowAgg (actual rows=200.00 loops=1)
--                ->  Bitmap Heap Scan on orders (actual rows=200.00 loops=1)
--                      Recheck Cond: (user_id = $1)
--                      ->  Bitmap Index Scan on orders_user_created (actual rows=200.00 loops=1)
--                            Index Cond: (user_id = $1)
--
-- after_page, custom plan:
--  Limit (actual rows=51.00 loops=1)
--    Buffers: shared hit=55
--    ->  Index Scan Backward using orders_user_created on orders (actual rows=51.00 loops=1)
--          Index Cond: ((user_id = '7'::bigint) AND (ROW(created_at, id) < ROW('2026-03-01 00:00:00+00'::timestamp with time zone, '100000'::bigint)))
