-- 仅识别经离线核实的起点。结构摘要取自原始 000001 至 000006、000007，
-- 已在 PostgreSQL 16 和 17 核对。忽略 schema 名称和已删除的列槽。
-- 未识别的结构必须人工核查，旧票是否排空仍由原 000007 持锁判断。
DO $$
DECLARE
    source text := current_setting('opengmp.source_version');
    ns oid := quote_ident(current_schema())::regnamespace;
    actual text;
BEGIN
    IF ns IS NULL THEN RAISE EXCEPTION 'missing target schema'; END IF;
    IF source='fresh' THEN
        IF EXISTS (SELECT FROM pg_class WHERE relnamespace=ns)
           OR EXISTS (SELECT FROM pg_proc WHERE pronamespace=ns)
           OR EXISTS (SELECT FROM pg_type WHERE typnamespace=ns) THEN
            RAISE EXCEPTION 'target schema is not empty';
        END IF;
        RETURN;
    END IF;

    WITH objects AS (
     SELECT * FROM pg_class WHERE relnamespace=ns
    ), definitions AS (
     SELECT 'relation '||relname||' '||relkind::text AS item FROM objects
     UNION ALL SELECT 'columns '||relname||' '||json_agg(json_build_array(attname,format_type(atttypid,atttypmod),
     attnotnull,attcollation,attidentity,attgenerated,pg_get_expr(adbin,adrelid)) ORDER BY attnum)::text
     FROM objects o JOIN pg_attribute ON attrelid=o.oid LEFT JOIN pg_attrdef d ON adrelid=attrelid AND adnum=attnum
     WHERE attnum>0 AND NOT attisdropped AND relkind='r' GROUP BY relname
     UNION ALL SELECT 'constraint '||relname||' '||conname||' '||pg_get_constraintdef(k.oid)||' '||convalidated
     FROM objects o JOIN pg_constraint k ON conrelid=o.oid
     UNION ALL SELECT pg_get_indexdef(oid) FROM objects WHERE relkind='i'
     UNION ALL SELECT pg_get_viewdef(oid) FROM objects WHERE relkind='v'
     UNION ALL SELECT pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace=ns
     UNION ALL SELECT pg_get_triggerdef(t.oid) FROM objects o JOIN pg_trigger t ON tgrelid=o.oid WHERE NOT tgisinternal
    ), normalized AS (SELECT replace(item,quote_ident(current_schema())||'.','') AS def FROM definitions)
    SELECT md5(string_agg(def,E'\n' ORDER BY def COLLATE "C")) INTO actual FROM normalized;

    IF source NOT IN ('6','7') OR actual IS DISTINCT FROM
        (CASE source WHEN '6' THEN '94d2601a913f3210eb3438ae2c3b8746'
                     WHEN '7' THEN '3f81e45edbe79f7700982c26749b060b' END) THEN
        RAISE EXCEPTION 'unknown or mixed schema';
    END IF;
END $$;
