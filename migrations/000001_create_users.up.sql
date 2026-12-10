-- 在一个事务内创建用户表。如果执行失败，数据库会撤销本次结构修改。
BEGIN;

CREATE TABLE users (
    -- 平台生成独立用户编号，供项目和资源等功能关联本地账号。
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- 门户来源与门户用户编号一起确定外部身份。旧系统编号可缺省。
    issuer TEXT NOT NULL,
    subject TEXT NOT NULL CHECK (subject <> ''),
    legacy_user_id TEXT,
    -- 门户可能不提供这些资料，因此允许为空。
    username TEXT,
    display_name TEXT,
    email TEXT,
    email_verified BOOLEAN,
    -- 平台自己维护角色和账号状态。首次创建的账号默认为普通启用用户。
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('user', 'admin')),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    -- 创建和修改时间保存在数据库。最近登录时间在建立会话时记录。
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_login_at TIMESTAMPTZ,
    -- 保证同一个门户账号只对应一个本地用户。
    UNIQUE (issuer, subject)
);

COMMIT;
