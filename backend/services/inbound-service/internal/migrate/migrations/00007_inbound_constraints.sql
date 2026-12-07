-- NOT VALID protects new writes immediately and preserves legacy rows for review.
DO $$
DECLARE
    rule RECORD;
BEGIN
    FOR rule IN SELECT * FROM (VALUES
        ('inbound_message', 'inbound_message_valid_status',
         $status$status IN ('received', 'processed', 'error:unknown_address', 'error:mismatch_from', 'error:no_attachments', 'error:too_large')$status$),
        ('inbound_message', 'inbound_message_nonnegative_counts', 'attachment_count >= 0 AND total_bytes >= 0'),
        ('inbound_attachment', 'inbound_attachment_nonnegative_size', 'size >= 0'),
        ('inbound_settings', 'inbound_settings_nonnegative_counts', 'webhook_count >= 0 AND error_count >= 0')
    ) AS rules(tbl, name, condition)
    LOOP
        IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = rule.tbl::regclass AND conname = rule.name) THEN
            EXECUTE format('ALTER TABLE %I ADD CONSTRAINT %I CHECK (%s) NOT VALID', rule.tbl, rule.name, rule.condition);
            BEGIN
                EXECUTE format('ALTER TABLE %I VALIDATE CONSTRAINT %I', rule.tbl, rule.name);
            EXCEPTION WHEN check_violation THEN
                RAISE WARNING 'Legacy rows violate %.%; review them before validation', rule.tbl, rule.name;
            END;
        END IF;
    END LOOP;
END $$;
