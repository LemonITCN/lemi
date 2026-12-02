-- 审计记录标记是否涉及本机文件连接（docs/desktop.md §5.3）：网络会话（包括对外服务里的实例管理员）的审计检索与导出
-- 一律看不到这些记录，只有经进程内通道的本机所有者能看全部。标记写在记录上，连接删除以后也能判断。
ALTER TABLE audit_log ADD COLUMN local_only INTEGER NOT NULL DEFAULT 0;
UPDATE audit_log SET local_only = 1 WHERE connection_id <> '' AND connection_id IN (SELECT id FROM connections WHERE local_only = 1);
