import Foundation

/// 表结构设计器的草稿模型（网页版 modules/designer/design.ts 的同一套规则）：TableInfo → 可编辑草稿 → 提交的 TableDesign。
/// 差异由服务端计算：列靠 orig_name 识别改名/新增，主键由主键索引决定，索引与外键按名称比较。
final class ColDraft {
    var origName = "", name = "", type = "", nullable = true
    var defMode = "none", defValue = ""   // none / null / value / expr
    var autoInc = false, pk = false, comment = "", charset = "", collation = "", onUpdate = "", invisible = false
    var generated = "", generationExpr = "", extra = ""
    /// PostgreSQL：identity 方式（by default / always）；改类型时的 USING 表达式（空 = "列"::新类型）
    var identity = "", using = ""

    init() {}
    init(_ c: JSON) {
        origName = c["name"].str; name = origName; type = c["type"].str; nullable = c["nullable"].boolValue
        if c["default"].isNull { defMode = "none" } else if c["default_is_expr"].boolValue { defMode = "expr"; defValue = c["default"].str } else if c["default"].str.uppercased() == "NULL" { defMode = "null" } else { defMode = "value"; defValue = c["default"].str }
        autoInc = c["auto_increment"].boolValue; pk = c["primary_key"].boolValue; comment = c["comment"].str
        charset = c["charset"].str; collation = c["collation"].str; onUpdate = c["on_update"].str; invisible = c["invisible"].boolValue
        generated = c["generated"].str; generationExpr = c["generation_expr"].str; extra = c["extra"].str
        identity = c["identity"].str
    }
    func copy() -> ColDraft { let d = ColDraft(); d.origName = origName; d.name = name; d.type = type; d.nullable = nullable; d.defMode = defMode; d.defValue = defValue; d.autoInc = autoInc; d.pk = pk; d.comment = comment; d.charset = charset; d.collation = collation; d.onUpdate = onUpdate; d.invisible = invisible; d.generated = generated; d.generationExpr = generationExpr; d.extra = extra; d.identity = identity; d.using = using; return d }
    var snapshot: String { [origName, name, type, String(nullable), defMode, defValue, String(autoInc), String(pk), comment, charset, collation, onUpdate, String(invisible), identity, using].joined(separator: "\u{1}") }
}

/// PostgreSQL 的检查约束；inherited 为从父表继承来的（只读显示，不提交）
final class CheckDraft {
    var origName = "", name = "", expr = "", notValid = false, inherited = false
    init() {}
    init(_ c: JSON) { origName = c["name"].str; name = origName; expr = c["expr"].str; notValid = c["not_valid"].boolValue; inherited = c["inherited"].boolValue }
    var snapshot: String { [origName, name, expr, String(notValid)].joined(separator: "\u{1}") }
}

final class IdxDraft {
    var origName = "", name = "", kind = "index" // index / unique / fulltext / spatial
    var columns: [(name: String, length: String)] = []
    var comment = "", origType = ""
    var locked = ""  // auto（SQLite UNIQUE 约束自动索引，不提交）/ expr（表达式索引，原样提交，只能删除）
    var raw: JSON = .null

    init() {}
    init(_ ix: JSON, dialect: String) {
        origName = ix["name"].str; name = origName; comment = ix["comment"].str; origType = ix["type"].str
        let t = origType.uppercased()
        kind = t == "FULLTEXT" ? "fulltext" : (t == "SPATIAL" ? "spatial" : (ix["unique"].boolValue ? "unique" : "index"))
        let lens = ix["lengths"].arrayValue
        columns = ix["columns"].stringArray.enumerated().map { (i, c) in (c, i < lens.count && lens[i].intValue > 0 ? String(lens[i].intValue) : "") }
        if dialect == "sqlite" && origName.hasPrefix("sqlite_autoindex_") { locked = "auto" } else if ix["columns"].stringArray.contains("(表达式)") { locked = "expr" }
        if !locked.isEmpty { raw = ix }
    }
    var columnsText: String {
        get { columns.map { $0.length.isEmpty ? $0.name : "\($0.name)(\($0.length))" }.joined(separator: ", ") }
        set {
            columns = newValue.split(separator: ",").map { part in
                let s = part.trimmingCharacters(in: .whitespaces)
                if let o = s.firstIndex(of: "("), s.hasSuffix(")") {
                    return (String(s[..<o]).trimmingCharacters(in: .whitespaces), String(s[s.index(after: o)..<s.index(before: s.endIndex)]))
                }
                return (s, "")
            }.filter { !$0.0.isEmpty }
        }
    }
    var snapshot: String { [origName, name, kind, columnsText, comment].joined(separator: "\u{1}") }
}

final class FkDraft {
    var origName = "", name = "", refDB = "", refTable = ""
    var pairs: [(column: String, ref: String)] = [("", "")]
    var onDelete = "", onUpdate = ""

    init(db: String) { refDB = db }
    init(_ fk: JSON) {
        origName = fk["name"].str; name = origName; refDB = fk["ref_database"].str; refTable = fk["ref_table"].str
        let refs = fk["ref_columns"].stringArray
        pairs = fk["columns"].stringArray.enumerated().map { ($0.element, $0.offset < refs.count ? refs[$0.offset] : "") }
        onDelete = fk["on_delete"].str.uppercased(); onUpdate = fk["on_update"].str.uppercased()
    }
    var columnsText: String {
        get { pairs.map { $0.column }.joined(separator: ", ") }
        set { let a = newValue.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }; pairs = a.enumerated().map { ($0.element, $0.offset < pairs.count ? pairs[$0.offset].ref : "") } }
    }
    var refText: String {
        get { pairs.map { $0.ref }.joined(separator: ", ") }
        set { let a = newValue.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }; pairs = (0..<max(a.count, pairs.count)).map { i in (i < pairs.count ? pairs[i].column : "", i < a.count ? a[i] : "") } }
    }
    var snapshot: String { [origName, name, refDB, refTable, columnsText, refText, onDelete, onUpdate].joined(separator: "\u{1}") }
}

final class TableDraft {
    var cols: [ColDraft] = []
    var idx: [IdxDraft] = []
    var fks: [FkDraft] = []
    var name = "", comment = "", engine = "", charset = "", collation = "", autoInc = ""
    var pkOrder: [String] = []
    var origAutoInc = ""
    /// PostgreSQL：表空间、检查约束
    var tablespace = ""
    var checks: [CheckDraft] = []

    static func from(_ t: JSON, dialect: String) -> TableDraft {
        let d = TableDraft()
        d.cols = t["columns"].arrayValue.map(ColDraft.init)
        let pk = t["indexes"].arrayValue.first { $0["primary"].boolValue }
        d.idx = t["indexes"].arrayValue.filter { !$0["primary"].boolValue }.map { IdxDraft($0, dialect: dialect) }
        d.fks = t["foreign_keys"].arrayValue.map(FkDraft.init)
        d.name = t["name"].str; d.comment = t["comment"].str; d.engine = t["engine"].str; d.charset = t["charset"].str; d.collation = t["collation"].str
        d.autoInc = t["auto_increment"].intValue > 0 ? String(t["auto_increment"].intValue) : ""
        d.origAutoInc = d.autoInc
        d.pkOrder = pk?["columns"].stringArray ?? d.cols.filter { $0.pk }.map { $0.name }
        d.tablespace = t["tablespace"].str
        d.checks = t["checks"].arrayValue.map(CheckDraft.init)
        return d
    }

    static func new(dialect: String) -> TableDraft {
        let d = TableDraft()
        let id = newColumn(dialect, "id")
        id.type = dialect == "mysql" ? "bigint unsigned" : (dialect == "postgres" ? "bigint" : "INTEGER")
        id.nullable = false; id.pk = true; id.autoInc = true
        d.cols = [id]
        d.engine = dialect == "mysql" ? "InnoDB" : ""
        d.charset = dialect == "mysql" ? "utf8mb4" : ""
        return d
    }

    static func newColumn(_ dialect: String, _ name: String = "") -> ColDraft {
        let c = ColDraft()
        c.name = name
        c.type = dialect == "mysql" ? "varchar(255)" : (dialect == "postgres" ? "text" : "TEXT")
        return c
    }

    var snapshot: String {
        (cols.map { $0.snapshot } + ["|"] + idx.map { $0.snapshot } + ["|"] + fks.map { $0.snapshot } + ["|"] + checks.map { $0.snapshot } + ["|", name, comment, engine, charset, collation, autoInc, tablespace]).joined(separator: "\u{2}")
    }

    /// 主键列（新列名）：原主键里仍是主键的列按原顺序在前，新加入主键的列按列顺序在后。
    func pkColumns() -> [String] {
        var out: [String] = []
        var used = Set<ObjectIdentifier>()
        for o in pkOrder { if let c = cols.first(where: { $0.origName == o && !$0.origName.isEmpty && $0.pk }) { out.append(c.name); used.insert(ObjectIdentifier(c)) } }
        for c in cols where c.pk && !used.contains(ObjectIdentifier(c)) { out.append(c.name) }
        return out
    }

    static func isTextType(_ t: String) -> Bool {
        t.range(of: "^\\s*(national\\s+)?(var)?char\\b|^\\s*(tiny|medium|long)?text\\b|^\\s*(enum|set)\\s*\\(", options: [.regularExpression, .caseInsensitive]) != nil
    }

    /// 草稿 → TableDesign（driver.TableDesign）。
    func design(dialect: String) -> JSON {
        let my = dialect == "mysql"
        let pg = dialect == "postgres"
        var indexes: [JSON] = []
        let pk = pkColumns()
        if !pk.isEmpty { indexes.append(["name": "PRIMARY", "columns": JSON(pk), "unique": true, "primary": true]) }
        for ix in idx {
            if ix.locked == "auto" { continue }
            if ix.locked == "expr" { indexes.append(ix.raw); continue }
            let o = ix.origType.uppercased()
            let type = ix.kind == "fulltext" ? "FULLTEXT" : (ix.kind == "spatial" ? "SPATIAL" : ((o == "FULLTEXT" || o == "SPATIAL") ? "BTREE" : ix.origType))
            indexes.append(["name": JSON(ix.name.trimmingCharacters(in: .whitespaces)), "columns": JSON(ix.columns.map { $0.name }),
                            "lengths": .array(ix.columns.map { JSON(my ? (Int($0.length) ?? 0) : 0) }), "unique": JSON(ix.kind == "unique"),
                            "primary": false, "type": JSON(type), "comment": JSON(my ? ix.comment : "")])
        }
        let ai = autoInc.trimmingCharacters(in: .whitespaces)
        let columns: [JSON] = cols.map { c in
            let (def, isExpr): (JSON, Bool) = {
                switch c.defMode {
                case "null": return ("NULL", false)
                case "value": return (JSON(c.defValue), false)
                case "expr": return (JSON(c.defValue.trimmingCharacters(in: .whitespaces)), true)
                default: return (.null, false)
                }
            }()
            let text = TableDraft.isTextType(c.type)
            var j: JSON = ["orig_name": JSON(c.origName), "name": JSON(c.name.trimmingCharacters(in: .whitespaces)), "type": JSON(c.type.trimmingCharacters(in: .whitespaces)),
                    "nullable": JSON(c.pk ? false : c.nullable), "default": def, "default_is_expr": JSON(isExpr), "auto_increment": JSON(c.autoInc),
                    "comment": JSON(my || pg ? c.comment : ""), "charset": JSON(my && text ? c.charset : ""), "collation": JSON((my || pg) && text ? c.collation : ""),
                    "primary_key": JSON(c.pk), "on_update": JSON(my ? c.onUpdate : ""), "invisible": JSON(my && c.invisible),
                    "generated": JSON(c.generated), "generation_expr": JSON(c.generationExpr)]
            if pg {
                j["identity"] = JSON(c.autoInc ? (c.identity.isEmpty ? "by default" : c.identity) : "")
                j["using"] = JSON(c.using.trimmingCharacters(in: .whitespaces))
            }
            return j
        }
        var out: JSON = [
            "name": JSON(name.trimmingCharacters(in: .whitespaces)), "comment": JSON(comment), "engine": JSON(my ? engine : ""),
            "charset": JSON(my ? charset : ""), "collation": JSON(my ? collation : ""),
            "auto_increment": JSON(!ai.isEmpty && ai != origAutoInc ? max(0, Int(ai) ?? 0) : 0),
            "columns": .array(columns), "indexes": .array(indexes),
            "foreign_keys": .array(fks.map { f in
                ["name": JSON(f.name.trimmingCharacters(in: .whitespaces)), "table": "", "columns": JSON(f.pairs.map { $0.column }),
                 "ref_database": JSON(f.refDB), "ref_table": JSON(f.refTable), "ref_columns": JSON(f.pairs.map { $0.ref }),
                 "on_delete": JSON(f.onDelete), "on_update": JSON(f.onUpdate)]
            }),
        ]
        if pg {
            // 检查约束总是带上（空数组表示删掉全部），继承来的不提交
            out["tablespace"] = JSON(tablespace.trimmingCharacters(in: .whitespaces))
            out["checks"] = JSON(checks.filter { !$0.inherited }.map { k -> JSON in
                ["name": JSON(k.name.trimmingCharacters(in: .whitespaces)), "expr": JSON(k.expr.trimmingCharacters(in: .whitespaces)), "not_valid": JSON(k.notValid)]
            })
        }
        return out
    }

    /// 提交前的本地检查（服务端还会再检查一遍）。返回 (分区, 文案)。
    func validate(dialect: String) -> [(String, String)] {
        var out: [(String, String)] = []
        if name.trimmingCharacters(in: .whitespaces).isEmpty { out.append(("options", tr("designer.err.tableName"))) }
        if cols.isEmpty { out.append(("columns", tr("designer.err.noColumns"))) }
        for k in checks where !k.inherited && k.expr.trimmingCharacters(in: .whitespaces).isEmpty {
            out.append(("options", tr("postgres.designer.checkExpr", ["name": k.name.isEmpty ? "?" : k.name])))
        }
        var seen = Set<String>()
        for (i, c) in cols.enumerated() {
            let n = c.name.trimmingCharacters(in: .whitespaces)
            if n.isEmpty { out.append(("columns", tr("designer.err.colName", n: i + 1))) } else if !seen.insert(n.lowercased()).inserted { out.append(("columns", tr("designer.err.colDup", ["name": n]))) }
            if dialect == "mysql" && c.type.trimmingCharacters(in: .whitespaces).isEmpty { out.append(("columns", tr("designer.err.colType", ["name": n.isEmpty ? String(i + 1) : n]))) }
            if c.defMode == "expr" && c.defValue.trimmingCharacters(in: .whitespaces).isEmpty { out.append(("columns", tr("designer.err.colExpr", ["name": n.isEmpty ? String(i + 1) : n]))) }
        }
        let names = Set(cols.map { $0.name.trimmingCharacters(in: .whitespaces) })
        var ixSeen = Set<String>()
        for (i, ix) in idx.enumerated() where ix.locked.isEmpty {
            let n = ix.name.trimmingCharacters(in: .whitespaces)
            if n.isEmpty { out.append(("indexes", tr("designer.err.idxName", n: i + 1))) } else if !ixSeen.insert(n.lowercased()).inserted { out.append(("indexes", tr("designer.err.idxDup", ["name": n]))) }
            if ix.columns.isEmpty { out.append(("indexes", tr("designer.err.idxCols", ["name": n.isEmpty ? String(i + 1) : n]))) }
            for c in ix.columns where !names.contains(c.name) { out.append(("indexes", tr("designer.err.idxMissing", ["name": n.isEmpty ? String(i + 1) : n, "col": c.name]))) }
        }
        for (i, f) in fks.enumerated() {
            let n = f.name.trimmingCharacters(in: .whitespaces).isEmpty ? String(i + 1) : f.name
            if dialect == "mysql" && f.name.trimmingCharacters(in: .whitespaces).isEmpty { out.append(("fks", tr("designer.err.fkName", n: i + 1))) }
            if f.refTable.isEmpty { out.append(("fks", tr("designer.err.fkRef", ["name": n]))) }
            if f.pairs.isEmpty || f.pairs.contains(where: { $0.column.isEmpty || $0.ref.isEmpty }) { out.append(("fks", tr("designer.err.fkCols", ["name": n]))) }
            for p in f.pairs where !p.column.isEmpty && !names.contains(p.column) { out.append(("fks", tr("designer.err.fkMissing", ["name": n, "col": p.column]))) }
        }
        return out
    }

    /// 改列名时同步更新索引与外键里的引用。
    func renameRefs(from: String, to: String) {
        guard !from.isEmpty, from != to else { return }
        for ix in idx { ix.columns = ix.columns.map { $0.name == from ? (to, $0.length) : $0 } }
        for f in fks { f.pairs = f.pairs.map { $0.column == from ? (to, $0.ref) : $0 } }
    }

    /// 删除列时移除索引与外键里的引用。
    func dropRefs(_ name: String) {
        for ix in idx where ix.locked.isEmpty { ix.columns.removeAll { $0.name == name } }
        for f in fks { f.pairs = f.pairs.map { $0.column == name ? ("", $0.ref) : $0 } }
    }

    static let mysqlTypes = ["int", "int unsigned", "bigint", "bigint unsigned", "tinyint", "tinyint(1)", "smallint", "mediumint", "decimal(10,2)", "float", "double", "bit(1)",
                             "varchar(255)", "varchar(64)", "char(36)", "text", "mediumtext", "longtext", "json", "enum('a','b')", "set('a','b')",
                             "date", "datetime", "datetime(3)", "timestamp", "time", "year", "blob", "mediumblob", "longblob", "binary(16)", "varbinary(255)", "geometry", "point"]
    static let sqliteTypes = ["INTEGER", "TEXT", "REAL", "NUMERIC", "BLOB", "BOOLEAN", "DATE", "DATETIME", "VARCHAR(255)", "DECIMAL(10,2)"]
    static let postgresTypes = ["integer", "bigint", "smallint", "serial", "bigserial", "numeric(10,2)", "real", "double precision", "boolean", "text", "varchar(255)", "char(36)",
                                "uuid", "json", "jsonb", "date", "timestamp", "timestamptz", "time", "interval", "bytea", "inet", "text[]"]
    static let engines = ["InnoDB", "MyISAM", "MEMORY", "ARCHIVE", "CSV", "Aria"]
    static let charsets = ["utf8mb4", "utf8mb3", "utf8", "latin1", "ascii", "binary", "gbk", "gb18030", "big5"]
    static let collations = ["utf8mb4_0900_ai_ci", "utf8mb4_0900_as_cs", "utf8mb4_general_ci", "utf8mb4_unicode_ci", "utf8mb4_unicode_520_ci", "utf8mb4_bin",
                             "utf8mb3_general_ci", "utf8mb3_unicode_ci", "utf8mb3_bin", "utf8_general_ci", "utf8_unicode_ci", "utf8_bin", "latin1_swedish_ci", "latin1_bin",
                             "ascii_general_ci", "ascii_bin", "binary", "gbk_chinese_ci", "gbk_bin", "gb18030_chinese_ci", "big5_chinese_ci"]
    static func fkActions(_ dialect: String) -> [String] { dialect == "mysql" ? ["RESTRICT", "CASCADE", "SET NULL", "NO ACTION"] : ["NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT"] }
    static func types(_ dialect: String) -> [String] { dialect == "mysql" ? mysqlTypes : (dialect == "postgres" ? postgresTypes : sqliteTypes) }
}
