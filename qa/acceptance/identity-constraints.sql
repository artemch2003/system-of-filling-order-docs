-- Exercise the constraints installed by the running identity service.
BEGIN;
DO $$
DECLARE
    invalid_name text;
    violated text;
BEGIN
    INSERT INTO companies (id, name, created_at, login_slug)
        VALUES ('edu-constraint-probe', 'Я', now(), 'edu-constraint-probe');
    UPDATE companies SET matching_mode = 'smart' WHERE id = 'edu-constraint-probe';

    FOREACH invalid_name IN ARRAY ARRAY['', '  ', E'\t\n', U&'\00A0'] LOOP
        BEGIN
            UPDATE companies SET name = invalid_name WHERE id = 'edu-constraint-probe';
            RAISE EXCEPTION 'The database accepted a blank company name';
        EXCEPTION WHEN check_violation THEN
            GET STACKED DIAGNOSTICS violated = CONSTRAINT_NAME;
            IF violated <> 'companies_nonblank_name' THEN RAISE; END IF;
        END;
    END LOOP;
    BEGIN
        INSERT INTO companies (id, name, created_at, login_slug, matching_mode)
            VALUES ('edu-constraint-bad', 'Проверка', now(), 'edu-constraint-bad', 'unknown');
        RAISE EXCEPTION 'The database accepted an unknown matching mode';
    EXCEPTION WHEN check_violation THEN
        GET STACKED DIAGNOSTICS violated = CONSTRAINT_NAME;
        IF violated <> 'companies_valid_matching_mode' THEN RAISE; END IF;
    END;
    RAISE NOTICE 'PASS company CHECKs: one-letter name and standard/smart accepted; four blank names and unknown mode rejected (23514).';
END $$;
ROLLBACK;
