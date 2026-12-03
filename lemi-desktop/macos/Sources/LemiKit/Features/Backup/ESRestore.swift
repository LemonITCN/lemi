import AppKit

/// Elasticsearch 还原向导用的对象清单（docs/drivers/elasticsearch.md §11.3，同网页版 modules/backup/esrestore.ts）：
/// 备份清单里库 _ 是索引，_data_stream、_alias、_component_template、_index_template、_template 各是一类对象；
/// 索引、数据流、别名可以改名（映射的键是备份里的名称），模板按原名还原，预检条目里写成 _<类型>/<名称>。
enum ESRestore {
    struct Object {
        let kind: String
        let name: String
        let docs: Int
    }

    private static let dbKind: [String: String] = [
        "_": "index", "_data_stream": "data_stream", "_alias": "alias",
        "_component_template": "component_template", "_index_template": "index_template", "_template": "template",
    ]
    /// 能改名的对象，按索引、数据流、别名排列
    static let mappableKinds = ["index", "data_stream", "alias"]
    /// 模板（按原名还原，只列名称）
    static let templateKinds = ["component_template", "index_template", "template"]

    /// 备份清单里这几类对象，按给定类型的顺序（早期的清单只有库 _，数据流也当索引）；同名只取第一个
    static func objects(_ manifest: JSON, kinds: [String]) -> [Object] {
        var out: [Object] = []
        var seen = Set<String>()
        for kind in kinds {
            for d in manifest["databases"].arrayValue where dbKind[d["Name"].str] == kind {
                for t in d["Tables"].arrayValue {
                    guard let n = t["Name"].string, !seen.contains(n) else { continue }
                    seen.insert(n)
                    out.append(Object(kind: kind, name: n, docs: t["Rows"].intValue))
                }
            }
        }
        return out
    }

    /// 预检条目里的对象：模板写成 _<类型>/<名称>；其他按清单里的类型（找不到的当索引，例如改名后的目标名）
    static func item(_ key: String, kinds: [String: String]) -> (kind: String, name: String) {
        for k in templateKinds where key.hasPrefix("_" + k + "/") { return (k, String(key.dropFirst(k.count + 2))) }
        return (kinds[key] ?? "index", key)
    }

    static func kindLabel(_ k: String) -> String {
        switch k {
        case "index": return tr("es.st.kind.index")
        case "data_stream": return tr("es.st.kind.datastream")
        case "alias": return tr("es.st.kind.alias")
        case "component_template": return tr("es.template.component_template")
        case "index_template": return tr("es.template.index_template")
        default: return tr("es.template.legacy_template")
        }
    }

    /// 类型标签：放在固定宽度的格子里靠左，各行的名称对齐
    static func kindTag(_ k: String) -> NSView {
        let b = Badge(kindLabel(k))
        b.translatesAutoresizingMaskIntoConstraints = false
        let box = NSView()
        box.translatesAutoresizingMaskIntoConstraints = false
        box.addSubview(b)
        NSLayoutConstraint.activate([b.leadingAnchor.constraint(equalTo: box.leadingAnchor), b.centerYAnchor.constraint(equalTo: box.centerYAnchor),
                                     box.widthAnchor.constraint(equalToConstant: 64), box.heightAnchor.constraint(equalTo: b.heightAnchor)])
        box.setContentHuggingPriority(.required, for: .horizontal)
        return box
    }

    /// 行多时在限定高度里滚动（名称映射、预检清单）
    static func bounded(_ content: NSStackView, width: CGFloat, maxHeight: CGFloat) -> NSScrollView {
        let doc = FlippedView()
        doc.translatesAutoresizingMaskIntoConstraints = false
        content.translatesAutoresizingMaskIntoConstraints = false
        doc.addSubview(content)
        NSLayoutConstraint.activate([content.topAnchor.constraint(equalTo: doc.topAnchor), content.leadingAnchor.constraint(equalTo: doc.leadingAnchor),
                                     content.trailingAnchor.constraint(equalTo: doc.trailingAnchor), content.bottomAnchor.constraint(equalTo: doc.bottomAnchor)])
        let s = NSScrollView()
        s.documentView = doc
        s.hasVerticalScroller = true
        s.autohidesScrollers = true
        s.drawsBackground = false
        s.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([doc.leadingAnchor.constraint(equalTo: s.contentView.leadingAnchor),
                                     doc.trailingAnchor.constraint(equalTo: s.contentView.trailingAnchor),
                                     doc.topAnchor.constraint(equalTo: s.contentView.topAnchor)])
        s.widthAnchor.constraint(equalToConstant: width).isActive = true
        s.heightAnchor.constraint(equalToConstant: min(maxHeight, ceil(content.fittingSize.height))).isActive = true
        return s
    }
}
