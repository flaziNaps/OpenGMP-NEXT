BEGIN;
-- 离线升级仍需锁住旧协议，不能把在途执行解释为已过期交付。
LOCK TABLE data_access, access_entries, access_events IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
 IF EXISTS (SELECT FROM data_access WHERE state <> 'RELEASED') THEN
  RAISE EXCEPTION 'legacy access not drained';
 END IF;
END $$;

DROP TRIGGER access_changes ON data_access;
DROP FUNCTION record_access_event();
DROP TABLE access_events;
DROP VIEW occupied_assets;

ALTER TABLE data_access ADD COLUMN closed_at timestamptz;
UPDATE data_access SET closed_at=changed_at;
ALTER TABLE data_access DROP COLUMN runtime_key, DROP COLUMN container_id,
 DROP COLUMN recovery, DROP COLUMN disabled, DROP COLUMN state, DROP COLUMN changed_at;
-- 冻结记录只依赖授权，过期后的历史清单不应阻挡资产回收。
ALTER TABLE access_entries DROP COLUMN dataset_id, DROP COLUMN version_id,
 DROP CONSTRAINT access_entries_file_id_fkey, DROP CONSTRAINT access_entries_access_id_fkey,
 ADD FOREIGN KEY(access_id) REFERENCES data_access(id) ON DELETE CASCADE;
CREATE INDEX access_retention ON data_access ((coalesce(closed_at, expires_at)));
COMMIT;
