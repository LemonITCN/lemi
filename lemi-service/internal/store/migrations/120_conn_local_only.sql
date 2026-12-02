-- 本机文件连接（原生客户端的本机内核，docs/desktop.md §5.3）：就地打开电脑上的 SQLite 文件，只给本机界面用。
-- 对外服务的网络会话、MCP、定时智能体任务都看不见（与不存在的连接一样）；服务器版不会有这种连接。
ALTER TABLE connections ADD COLUMN local_only INTEGER NOT NULL DEFAULT 0;
