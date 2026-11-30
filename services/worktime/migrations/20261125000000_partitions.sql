CREATE FUNCTION ensure_monthly_partitions(parent regclass, from_month date, to_month date) RETURNS integer
LANGUAGE plpgsql AS $$
DECLARE
    m date := date_trunc('month', from_month)::date;
    created integer := 0;
    name text;
    timestamped boolean;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('ensure_monthly_partitions:' || parent::text, 0));
    SELECT a.atttypid = 'timestamptz'::regtype INTO timestamped
    FROM pg_partitioned_table p JOIN pg_attribute a ON a.attrelid = p.partrelid AND a.attnum = p.partattrs[0]
    WHERE p.partrelid = parent;
    WHILE m < to_month LOOP
        name := format('%s_%s', parent::text, to_char(m, 'YYYY_MM'));
        IF to_regclass(name) IS NULL THEN
            IF timestamped THEN
                EXECUTE format('CREATE TABLE %I PARTITION OF %s FOR VALUES FROM (%L) TO (%L)', name, parent,
                    m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
            ELSE
                EXECUTE format('CREATE TABLE %I PARTITION OF %s FOR VALUES FROM (%L) TO (%L)', name, parent,
                    m, (m + interval '1 month')::date);
            END IF;
            created := created + 1;
        END IF;
        m := (m + interval '1 month')::date;
    END LOOP;
    RETURN created;
END
$$;

SELECT ensure_monthly_partitions('attendance_events_copy', make_date(extract(year FROM now())::int - 3, 1, 1), (date_trunc('month', now()) + interval '4 months')::date);
SELECT ensure_monthly_partitions('corrections', make_date(extract(year FROM now())::int - 3, 1, 1), (date_trunc('month', now()) + interval '4 months')::date);
