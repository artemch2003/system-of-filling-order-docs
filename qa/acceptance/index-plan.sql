-- Compare the actual list query on the same 10,000 fictional messages.
-- A temporary copy keeps business data and indexes untouched.
BEGIN;
CREATE TEMP TABLE plan_messages (LIKE public.inbound_message INCLUDING DEFAULTS);
INSERT INTO plan_messages (id, provider_message_id, company_id, received_at)
SELECT n::text, 'demo-' || n, 'company-' || (n % 100),
       timestamptz '2026-01-01 00:00:00+00' + n * interval '1 minute'
FROM generate_series(1, 10000) AS n;
ANALYZE plan_messages;

PREPARE list_recent AS
SELECT id, provider_message_id, subject, envelope_from, envelope_to, received_at,
       company_id, status, error_code, attachment_count, total_bytes
FROM plan_messages WHERE company_id = 'company-19'
ORDER BY received_at DESC LIMIT 20;

EXPLAIN (ANALYZE, BUFFERS) EXECUTE list_recent;
CREATE INDEX demo_company_received ON plan_messages (company_id, received_at DESC);
ANALYZE plan_messages;
EXPLAIN (ANALYZE, BUFFERS) EXECUTE list_recent;
ROLLBACK;
