//! MySQL 权限分组（与服务端 driver/mysql/admin.go 的 privWhitelist 一致）与各授权范围允许的权限。

/// 权限分组：分组键（dbusers.group.<键>）与权限。
pub const PRIV_GROUPS: [(&str, &[&str]); 4] = [
    ("data", &["SELECT", "INSERT", "UPDATE", "DELETE"]),
    ("structure", &["CREATE", "DROP", "ALTER", "INDEX", "REFERENCES", "CREATE VIEW", "SHOW VIEW", "TRIGGER"]),
    ("routine", &["EXECUTE", "CREATE ROUTINE", "ALTER ROUTINE", "EVENT"]),
    ("other", &["LOCK TABLES", "CREATE TEMPORARY TABLES", "PROCESS", "RELOAD", "SHOW DATABASES", "REPLICATION CLIENT", "REPLICATION SLAVE"]),
];

/// 只能全局授予的权限（ON *.*）。
const GLOBAL_ONLY: [&str; 5] = ["PROCESS", "RELOAD", "SHOW DATABASES", "REPLICATION CLIENT", "REPLICATION SLAVE"];

/// 表级允许的权限。
const TABLE_OK: [&str; 13] = ["ALL PRIVILEGES", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER", "INDEX", "REFERENCES", "CREATE VIEW", "SHOW VIEW", "TRIGGER"];

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Scope {
    Global,
    Db,
    Table,
}

pub fn scope_of(database: &str, table: &str) -> Scope {
    if database.is_empty() || database == "*" {
        Scope::Global
    } else if table.is_empty() {
        Scope::Db
    } else {
        Scope::Table
    }
}

pub fn allowed_at(privilege: &str, scope: Scope) -> bool {
    match scope {
        Scope::Global => true,
        Scope::Db => !GLOBAL_ONLY.contains(&privilege),
        Scope::Table => TABLE_OK.contains(&privilege),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scopes() {
        assert_eq!(scope_of("*", ""), Scope::Global);
        assert_eq!(scope_of("app", ""), Scope::Db);
        assert_eq!(scope_of("app", "t"), Scope::Table);
        assert!(allowed_at("PROCESS", Scope::Global));
        assert!(!allowed_at("PROCESS", Scope::Db));
        assert!(!allowed_at("EXECUTE", Scope::Table));
        assert!(allowed_at("SELECT", Scope::Table));
    }
}
