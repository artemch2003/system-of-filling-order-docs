-- Keep historical rows intact while enforcing both rules on every new write.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'companies'::regclass
                   AND conname = 'companies_nonblank_name') THEN
        -- Use Unicode White_Space, as Go strings.TrimSpace does, independently of the DB locale.
        ALTER TABLE companies ADD CONSTRAINT companies_nonblank_name
            CHECK (name COLLATE "C" ~ U&'[^\0009-\000D\0020\0085\00A0\1680\2000-\200A\2028\2029\202F\205F\3000]') NOT VALID;
        BEGIN
            ALTER TABLE companies VALIDATE CONSTRAINT companies_nonblank_name;
        EXCEPTION WHEN check_violation THEN
            RAISE WARNING 'Historic company names are blank. Review them before validating companies_nonblank_name.';
        END;
    END IF;

    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'companies'::regclass
                   AND conname = 'companies_valid_matching_mode') THEN
        ALTER TABLE companies ADD CONSTRAINT companies_valid_matching_mode
            CHECK (matching_mode IN ('standard', 'smart')) NOT VALID;
        BEGIN
            ALTER TABLE companies VALIDATE CONSTRAINT companies_valid_matching_mode;
        EXCEPTION WHEN check_violation THEN
            RAISE WARNING 'Historic matching modes are invalid. Review them before validating companies_valid_matching_mode.';
        END;
    END IF;
END $$;
