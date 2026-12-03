//! Elasticsearch / OpenSearch（驱动 elasticsearch，查询语言 es；docs/drivers/elasticsearch.md §12，网页版 src/drivers/elasticsearch）：
//! 索引结构页（概览、映射、设置、别名、模板定义）、新建索引 / 模板对话框、索引节点的驱动菜单与动作参数、
//! 结果行的整篇 _source 编辑器（部分更新、if_seq_no 乐观并发）与复制为新文档。修改一律先预览请求再执行。
//! 着色、切分、格式化、分类都在核心（lang.*），这里只登记界面约定（LanguageSpec）。

mod action_form;
mod create_index;
mod devtools;
mod doc_editor;
mod docdiff;
mod forms;
mod kit;
mod ojson;
mod plan;
mod selftest;
mod structure;
mod template;
mod ui;

use std::rc::Rc;

use crate::app::selftest::{Env, Report};
use crate::features::drivers::{self, DriverUi, LanguageSpec};

pub const DRIVER: &str = "elasticsearch";

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {
    drivers::register(
        DRIVER,
        DriverUi {
            structure: Some(Rc::new(structure::build)),
            menu: Some(Rc::new(ui::node_menu)),
            actions: ui::actions(),
            row_menu: Some(Rc::new(ui::row_menu)),
            action_fields: Some(Rc::new(ui::action_fields)),
            ..Default::default()
        },
    );
    // 搜索结果默认表格视图（网页版 es 没有设 docView）；执行前确认同网页版 dangerOf
    drivers::register_language("es", LanguageSpec { doc_view: "table", browse_template: Some(devtools::browse_request), danger: Some(devtools::danger_text) });
}

/// 自测：写死数据的样例页（不联网）；设置了 LEMI_SELFTEST_ES=主机:端口 时另外连真库核对。
pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
