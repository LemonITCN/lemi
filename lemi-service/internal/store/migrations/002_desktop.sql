-- 原生客户端（docs/desktop.md §5.1、§6）：
-- 本机所有者：原生客户端本机内核自动创建的实例管理员，只能经进程内通道使用，任何网络登录一律失败、不能删除。
ALTER TABLE users ADD COLUMN local_owner INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX users_local_owner ON users(local_owner) WHERE local_owner = 1;

-- 客户端会话：登录请求带 client 字段（Lemi 客户端）时建立，空闲 14 天失效、最长 30 天；登录设备列表显示客户端名称。
ALTER TABLE sessions ADD COLUMN client_kind TEXT NOT NULL DEFAULT '';      -- '' 浏览器 | desktop
ALTER TABLE sessions ADD COLUMN client_name TEXT NOT NULL DEFAULT '';      -- 客户端自报的主机名
ALTER TABLE sessions ADD COLUMN client_platform TEXT NOT NULL DEFAULT '';  -- macos | windows | linux
ALTER TABLE sessions ADD COLUMN client_version TEXT NOT NULL DEFAULT '';
