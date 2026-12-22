-- 运维离线确认来源。这里只检查迁移所需的结构，排空仍由 000007 持锁判断。
DO $$
DECLARE
    source text := current_setting('opengmp.source_version');
    ns oid := quote_ident(current_schema())::regnamespace;
    legacy boolean := source = '6';
    item record;
    entries oid;
    access_table oid;
BEGIN
    IF ns IS NULL THEN RAISE EXCEPTION 'missing target schema'; END IF;
    -- 后续历史 SQL 使用未限定名称，避免临时表或其他 schema 遮蔽已检查的对象。
    PERFORM set_config('search_path', quote_ident(current_schema()) || ', pg_temp', false);
    IF source='fresh' THEN
        IF EXISTS (SELECT FROM pg_class WHERE relnamespace=ns)
           OR EXISTS (SELECT FROM pg_proc WHERE pronamespace=ns)
           OR EXISTS (SELECT FROM pg_type WHERE typnamespace=ns) THEN
            RAISE EXCEPTION 'target schema is not empty';
        END IF;
        RETURN;
    END IF;

    IF source NOT IN ('6','7') THEN RAISE EXCEPTION 'unsupported migration source'; END IF;

    -- 共同业务表只取关键标识。最后一列表示是否要求 NOT NULL。
    FOR item IN
        SELECT * FROM (VALUES
            ('users','id','uuid',true), ('projects','id','uuid',true),
            ('file_storage','id','uuid',true), ('file_storage','bound','bool',true),
            ('file_usage','user_id','uuid',true), ('files','id','uuid',true),
            ('datasets','id','uuid',true), ('models','id','uuid',true),
            ('model_versions','id','uuid',true),
            ('data_access','id','uuid',true), ('data_access','owner_id','uuid',true),
            ('data_access','digest','bytea',true), ('data_access','expires_at','timestamptz',true),
            ('access_entries','access_id','uuid',true), ('access_entries','file_id','uuid',true),
            ('access_entries','path','text',true), ('access_entries','size_bytes','int8',true),
            ('access_entries','sha256','text',true)
        ) AS common(tbl,col,typ,required)
        UNION ALL SELECT * FROM (VALUES
            ('data_access','state','text',true), ('data_access','recovery','bytea',true),
            ('data_access','changed_at','timestamptz',true), ('data_access','disabled','bool',true),
            ('data_access','runtime_key','text',false), ('data_access','container_id','text',false),
            ('access_entries','dataset_id','uuid',false), ('access_entries','version_id','uuid',false),
            ('access_events','access_id','uuid',true), ('access_events','state','text',true),
            ('access_events','happened_at','timestamptz',true), ('access_events','seq','int8',true)
        ) AS old_columns WHERE legacy
        UNION ALL SELECT 'data_access','closed_at','timestamptz',false WHERE NOT legacy
    LOOP
        IF NOT EXISTS (
            SELECT FROM pg_class c JOIN pg_attribute a ON a.attrelid=c.oid
            WHERE c.relnamespace=ns AND c.relname=item.tbl AND c.relkind='r'
              AND a.attname=item.col AND NOT a.attisdropped AND a.atttypid=item.typ::regtype
              AND a.attnotnull=item.required AND a.attgenerated=''
        ) THEN
            RAISE EXCEPTION 'missing or invalid table column %.% (expected %, not null %)',
                item.tbl, item.col, item.typ, item.required;
        END IF;
    END LOOP;

    SELECT oid INTO access_table FROM pg_class WHERE relnamespace=ns AND relname='data_access';
    SELECT oid INTO entries FROM pg_class WHERE relnamespace=ns AND relname='access_entries';
    SELECT attrelid, attname INTO item FROM pg_attribute
    WHERE NOT attisdropped AND (
        (legacy AND attrelid=access_table AND attname='closed_at') OR
        (NOT legacy AND attrelid=access_table AND attname IN
            ('state','recovery','changed_at','disabled','runtime_key','container_id')) OR
        (NOT legacy AND attrelid=entries AND attname IN ('dataset_id','version_id')));
    IF FOUND THEN RAISE EXCEPTION 'conflicting column %.%', item.attrelid::regclass, item.attname; END IF;

    -- 000007 按名称删除两个外键。当前清单仅随授权级联，不再依赖文件。
    FOR item IN
        SELECT 'access_entries' AS child, 'access_id' AS col, 'data_access' AS parent, NOT legacy AS cascading
        UNION ALL SELECT 'data_access','owner_id','users',false
        UNION ALL SELECT 'access_entries','file_id','files',false WHERE legacy
        UNION ALL SELECT 'access_entries','dataset_id','datasets',false WHERE legacy
        UNION ALL SELECT 'access_entries','version_id','model_versions',false WHERE legacy
        UNION ALL SELECT 'access_events','access_id','data_access',false WHERE legacy
    LOOP
        IF NOT EXISTS (
            SELECT FROM pg_constraint k
            JOIN pg_class c ON c.oid=k.conrelid
            JOIN pg_attribute a ON a.attrelid=c.oid AND k.conkey=ARRAY[a.attnum]
            JOIN pg_class p ON p.oid=k.confrelid
            JOIN pg_attribute b ON b.attrelid=p.oid AND k.confkey=ARRAY[b.attnum]
            WHERE c.relnamespace=ns AND c.relname=item.child AND k.contype='f' AND k.convalidated
              AND a.attname=item.col AND p.relnamespace=ns AND p.relname=item.parent AND b.attname='id'
              AND k.confdeltype::text=CASE WHEN item.cascading THEN 'c' ELSE 'a' END
              AND (NOT legacy OR item.child<>'access_entries' OR item.col NOT IN ('access_id','file_id')
                   OR k.conname='access_entries_'||item.col||'_fkey')
        ) THEN
            RAISE EXCEPTION 'invalid foreign key or delete action on %.%', item.child, item.col;
        END IF;
    END LOOP;
    IF (SELECT count(*) FROM pg_constraint WHERE conrelid=entries AND contype='f')
        <> (CASE WHEN legacy THEN 4 ELSE 1 END) THEN
        RAISE EXCEPTION 'unexpected access_entries foreign key (check file_id)';
    END IF;

    IF legacy THEN
        IF EXISTS (SELECT FROM pg_class WHERE relnamespace=ns AND relname='access_retention') THEN
            RAISE EXCEPTION 'conflicting access_retention index name';
        END IF;
        IF NOT EXISTS (SELECT FROM pg_class WHERE relnamespace=ns AND relname='occupied_assets' AND relkind='v') THEN
            RAISE EXCEPTION 'missing or invalid occupied_assets view';
        END IF;
        IF NOT EXISTS (
            SELECT FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid
            WHERE t.tgrelid=access_table AND t.tgname='access_changes' AND t.tgenabled IN ('O','A')
              AND p.pronamespace=ns AND p.proname='record_access_event' AND p.pronargs=0
        ) THEN
            RAISE EXCEPTION 'invalid access_changes trigger or record_access_event function';
        END IF;
    ELSIF EXISTS (SELECT FROM pg_class WHERE relnamespace=ns AND relname IN ('access_events','occupied_assets'))
       OR EXISTS (SELECT FROM pg_proc WHERE pronamespace=ns AND proname='record_access_event')
       OR EXISTS (SELECT FROM pg_trigger WHERE tgrelid=access_table AND tgname='access_changes') THEN
        RAISE EXCEPTION 'legacy access_events, occupied_assets or event trigger/function remains';
    END IF;
END $$;
