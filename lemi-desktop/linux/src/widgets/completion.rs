//! SQL 补全提供者（GtkSourceCompletionProvider）：候选来自核心 `lang.complete`（按别名、表、列、关键字、
//! 函数排序，规则与网页版一致）。继续输入时在已取回的候选里按前缀过滤，不重复请求。

use std::cell::RefCell;
use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::subclass::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};
use sourceview5::subclass::prelude::*;

use crate::core::icons::IconPaintable;
use crate::core::rpc::call;
use crate::widgets::sql_editor::Utf16Map;

/// 补全的目标（由编辑器所在的控制台设置）。
#[derive(Clone, Debug, Default)]
pub struct CompletionTarget {
    pub server: String,
    pub connection_id: String,
    pub catalog: String,
    pub db: String,
    pub language: String,
}

// ---------- 候选项 ----------

mod proposal_imp {
    use super::*;

    #[derive(Default)]
    pub struct Proposal {
        pub label: RefCell<String>,
        pub kind: RefCell<String>,
        pub detail: RefCell<String>,
        pub insert: RefCell<String>,
        /// 被替换的区间（UTF-16，请求时的文本）
        pub from: std::cell::Cell<i64>,
        pub to: std::cell::Cell<i64>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for Proposal {
        const NAME: &'static str = "LemiCompletionProposal";
        type Type = super::Proposal;
        type Interfaces = (sourceview5::CompletionProposal,);
    }

    impl ObjectImpl for Proposal {}
    impl CompletionProposalImpl for Proposal {}
}

glib::wrapper! {
    pub struct Proposal(ObjectSubclass<proposal_imp::Proposal>) @implements sourceview5::CompletionProposal;
}

impl Proposal {
    fn new(item: &Value, from: i64, to: i64) -> Self {
        let p: Self = glib::Object::new();
        let s = |k: &str| item.get(k).and_then(Value::as_str).unwrap_or("").to_string();
        let imp = p.imp();
        imp.label.replace(s("label"));
        imp.kind.replace(s("kind"));
        imp.detail.replace(s("detail"));
        let ins = s("insert");
        imp.insert.replace(if ins.is_empty() { s("label") } else { ins });
        imp.from.set(from);
        imp.to.set(to);
        p
    }

    fn label(&self) -> String {
        self.imp().label.borrow().clone()
    }
}

fn kind_icon(kind: &str) -> &'static str {
    match kind {
        "table" => "table",
        "view" => "view",
        "column" | "field" => "column",
        "keyword" => "hash",
        "function" => "function",
        "alias" => "at",
        "database" | "schema" => "database",
        "procedure" => "procedure",
        "command" => "terminal",
        "index" => "index",
        "collection" => "folder",
        "key" => "key",
        _ => "dot",
    }
}

// ---------- 提供者 ----------

mod provider_imp {
    use super::*;

    #[derive(Default)]
    pub struct Provider {
        pub target: RefCell<Option<Rc<RefCell<CompletionTarget>>>>,
        pub word: Rc<RefCell<String>>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for Provider {
        const NAME: &'static str = "LemiCompletionProvider";
        type Type = super::LemiCompletion;
        type Interfaces = (sourceview5::CompletionProvider,);
    }

    impl ObjectImpl for Provider {}

    impl CompletionProviderImpl for Provider {
        fn title(&self) -> Option<glib::GString> {
            Some("Lemi".into())
        }

        fn priority(&self, _context: &sourceview5::CompletionContext) -> i32 {
            100
        }

        fn is_trigger(&self, _iter: &gtk::TextIter, c: char) -> bool {
            c == '.'
        }

        fn display(&self, _context: &sourceview5::CompletionContext, proposal: &sourceview5::CompletionProposal, cell: &sourceview5::CompletionCell) {
            let Some(p) = proposal.downcast_ref::<Proposal>() else { return };
            let imp = p.imp();
            match cell.column() {
                sourceview5::CompletionColumn::Icon => {
                    cell.set_paintable(&IconPaintable::new(kind_icon(&imp.kind.borrow())));
                }
                sourceview5::CompletionColumn::TypedText => cell.set_text(Some(&imp.label.borrow())),
                sourceview5::CompletionColumn::After => {
                    let d = imp.detail.borrow();
                    cell.set_text(if d.is_empty() { None } else { Some(d.as_str()) });
                }
                sourceview5::CompletionColumn::Comment => cell.set_text(None),
                _ => cell.set_text(None),
            }
        }

        fn activate(&self, context: &sourceview5::CompletionContext, proposal: &sourceview5::CompletionProposal) {
            let Some(p) = proposal.downcast_ref::<Proposal>() else { return };
            let Some(buffer) = context.buffer() else { return };
            let text = buffer.text(&buffer.start_iter(), &buffer.end_iter(), true).to_string();
            let map = Utf16Map::new(&text);
            let imp = p.imp();
            let insert_at = buffer.iter_at_mark(&buffer.get_insert());
            let from = map.to_char(imp.from.get());
            // 用户在取回候选后又输入了字符：替换到当前光标为止
            let mut start = buffer.iter_at_offset(from);
            let mut end = if insert_at.offset() >= from { insert_at } else { buffer.iter_at_offset(map.to_char(imp.to.get())) };
            if let Some((ws, we)) = context.bounds() {
                if ws.offset() < start.offset() || start.offset() > insert_at.offset() {
                    start = ws;
                    end = we;
                }
            }
            buffer.begin_user_action();
            buffer.delete(&mut start, &mut end);
            buffer.insert(&mut start, &imp.insert.borrow());
            buffer.end_user_action();
        }

        fn refilter(&self, context: &sourceview5::CompletionContext, model: &gio::ListModel) {
            self.word.replace(context.word().to_string());
            if let Some(f) = model.downcast_ref::<gtk::FilterListModel>().and_then(|m| m.filter()) {
                f.changed(gtk::FilterChange::Different);
            }
        }

        fn populate_future(&self, context: &sourceview5::CompletionContext) -> Pin<Box<dyn Future<Output = Result<gio::ListModel, glib::Error>>>> {
            let target = self.target.borrow().as_ref().map(|t| t.borrow().clone()).unwrap_or_default();
            let explicit = context.activation() == sourceview5::CompletionActivation::UserRequested;
            let buffer = context.buffer();
            let word = self.word.clone();
            word.replace(context.word().to_string());
            Box::pin(async move {
                let empty = || -> gio::ListModel { gio::ListStore::new::<Proposal>().upcast() };
                let Some(buffer) = buffer else { return Ok(empty()) };
                if target.connection_id.is_empty() {
                    return Ok(empty());
                }
                let text = buffer.text(&buffer.start_iter(), &buffer.end_iter(), true).to_string();
                let map = Utf16Map::new(&text);
                let pos = map.to_u16(buffer.iter_at_mark(&buffer.get_insert()).offset());
                let r = call(
                    "lang.complete",
                    json!({
                        "server": target.server, "connection_id": target.connection_id, "catalog": target.catalog,
                        "db": target.db, "language": target.language, "text": text, "pos": pos, "explicit": explicit,
                    }),
                )
                .await
                .map_err(|e| glib::Error::new(gio::IOErrorEnum::Failed, &e.text()))?;
                let from = r.get("from").and_then(Value::as_i64).unwrap_or(pos);
                let to = r.get("to").and_then(Value::as_i64).unwrap_or(pos);
                let store = gio::ListStore::new::<Proposal>();
                let mut items: Vec<&Value> = r.get("items").and_then(Value::as_array).map(|a| a.iter().collect()).unwrap_or_default();
                items.sort_by(|a, b| {
                    let sa = a.get("sort").map(|v| v.to_string()).unwrap_or_default();
                    let sb = b.get("sort").map(|v| v.to_string()).unwrap_or_default();
                    sa.cmp(&sb)
                });
                for it in items.into_iter().take(500) {
                    store.append(&Proposal::new(it, from, to));
                }
                let w = word.clone();
                let filter = gtk::CustomFilter::new(move |o| {
                    let Some(p) = o.downcast_ref::<Proposal>() else { return false };
                    let w = w.borrow().to_lowercase();
                    w.is_empty() || p.label().to_lowercase().starts_with(&w) || p.label().to_lowercase().contains(&w)
                });
                let model = gtk::FilterListModel::new(Some(store), Some(filter));
                Ok(model.upcast())
            })
        }
    }
}

glib::wrapper! {
    pub struct LemiCompletion(ObjectSubclass<provider_imp::Provider>) @implements sourceview5::CompletionProvider;
}

impl LemiCompletion {
    pub fn new(target: Rc<RefCell<CompletionTarget>>) -> Self {
        let p: Self = glib::Object::new();
        p.imp().target.replace(Some(target));
        p
    }
}
