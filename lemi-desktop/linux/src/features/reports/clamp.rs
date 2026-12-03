//! 限宽居中的容器（阅读视图的正文栏）：子控件最宽 `max` 像素、两侧至少留 `pad`，窗口窄时跟着变窄（按宽求高）。

use std::cell::{Cell, RefCell};

use gtk::glib;
use gtk::prelude::*;
use gtk::subclass::prelude::*;

mod imp {
    use super::*;

    #[derive(Default)]
    pub struct Clamp {
        pub child: RefCell<Option<gtk::Widget>>,
        pub max: Cell<i32>,
        pub pad: Cell<i32>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for Clamp {
        const NAME: &'static str = "LemiReportClamp";
        type Type = super::Clamp;
        type ParentType = gtk::Widget;
    }

    impl ObjectImpl for Clamp {
        fn dispose(&self) {
            if let Some(c) = self.child.take() {
                c.unparent();
            }
        }
    }

    impl Clamp {
        /// 给定外宽时子控件的宽度。
        fn child_width(&self, child: &gtk::Widget, outer: i32) -> i32 {
            let (cmin, _, _, _) = child.measure(gtk::Orientation::Horizontal, -1);
            (outer - 2 * self.pad.get()).min(self.max.get()).max(cmin)
        }
    }

    impl WidgetImpl for Clamp {
        fn request_mode(&self) -> gtk::SizeRequestMode {
            gtk::SizeRequestMode::HeightForWidth
        }

        fn measure(&self, orientation: gtk::Orientation, for_size: i32) -> (i32, i32, i32, i32) {
            let Some(child) = self.child.borrow().clone() else { return (0, 0, -1, -1) };
            let pad = self.pad.get();
            if orientation == gtk::Orientation::Horizontal {
                let (min, nat, _, _) = child.measure(orientation, -1);
                (min + 2 * pad, nat.min(self.max.get()).max(min) + 2 * pad, -1, -1)
            } else {
                let w = if for_size < 0 { -1 } else { self.child_width(&child, for_size) };
                let (min, nat, _, _) = child.measure(orientation, w);
                (min, nat, -1, -1)
            }
        }

        fn size_allocate(&self, width: i32, height: i32, _baseline: i32) {
            let Some(child) = self.child.borrow().clone() else { return };
            let cw = self.child_width(&child, width);
            let x = ((width - cw) / 2).max(0);
            child.size_allocate(&gtk::Allocation::new(x, 0, cw, height), -1);
        }
    }
}

glib::wrapper! {
    pub struct Clamp(ObjectSubclass<imp::Clamp>)
        @extends gtk::Widget,
        @implements gtk::Accessible, gtk::Buildable, gtk::ConstraintTarget;
}

impl Clamp {
    pub fn new(child: &impl IsA<gtk::Widget>, max: i32, pad: i32) -> Self {
        let c: Clamp = glib::Object::new();
        c.imp().max.set(max);
        c.imp().pad.set(pad);
        child.set_parent(&c);
        c.imp().child.replace(Some(child.clone().upcast()));
        c.set_hexpand(true);
        c
    }
}
