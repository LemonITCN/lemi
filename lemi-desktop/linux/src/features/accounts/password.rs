//! 口令输入：默认隐藏，可切换显示；「生成」从系统随机源取均匀随机字符（大小写字母、数字、符号各至少一个，
//! 满足 validate_password 的常见策略），生成后自动显示并可复制。

use std::io::Read;
use std::rc::Rc;

use gtk::prelude::*;

use crate::core::{icons, tr};
use crate::widgets::util;

const UPPER: &str = "ABCDEFGHJKLMNPQRSTUVWXYZ";
const LOWER: &str = "abcdefghijkmnopqrstuvwxyz";
const DIGIT: &str = "23456789";
const SYMBOL: &str = "-_.+=@#%";

pub struct PasswordField {
    pub root: gtk::Box,
    pub entry: gtk::Entry,
    eye: gtk::ToggleButton,
}

/// 系统随机源的 n 个 u32（/dev/urandom；读不到时退回 GLib 的随机数）。
fn random_u32s(n: usize) -> Vec<u32> {
    let mut buf = vec![0u8; n * 4];
    let ok = std::fs::File::open("/dev/urandom").and_then(|mut f| f.read_exact(&mut buf)).is_ok();
    if !ok {
        return (0..n).map(|_| gtk::glib::random_int()).collect();
    }
    buf.chunks(4).map(|c| u32::from_le_bytes([c[0], c[1], c[2], c[3]])).collect()
}

/// 均匀随机取 n 个字符（拒绝采样，避免取模偏差）。
fn pick(chars: &[char], n: usize) -> String {
    let len = chars.len() as u64;
    let limit = ((1u64 << 32) / len * len) as u64;
    let mut out = String::with_capacity(n);
    while out.chars().count() < n {
        for x in random_u32s(n * 2 + 8) {
            if (x as u64) < limit {
                out.push(chars[(x as u64 % len) as usize]);
                if out.chars().count() == n {
                    break;
                }
            }
        }
    }
    out
}

/// 生成随机口令（各类字符至少一个）。
pub fn generate(len: usize) -> String {
    let all: Vec<char> = [UPPER, LOWER, DIGIT, SYMBOL].concat().chars().collect();
    for _ in 0..50 {
        let p = pick(&all, len);
        if [UPPER, LOWER, DIGIT, SYMBOL].iter().all(|set| p.chars().any(|c| set.contains(c))) {
            return p;
        }
    }
    pick(&all, len)
}

impl PasswordField {
    pub fn new(len: usize) -> Rc<Self> {
        let root = util::hbox(0);
        root.add_css_class("linked");
        let entry = gtk::Entry::new();
        entry.set_visibility(false);
        entry.set_input_purpose(gtk::InputPurpose::Password);
        entry.add_css_class("lemi-mono");
        entry.set_hexpand(true);
        entry.set_widget_name("password");
        entry.set_activates_default(true);
        let eye = gtk::ToggleButton::new();
        eye.set_child(Some(&icons::image("eye", 16)));
        eye.set_tooltip_text(Some(&tr("dbusers.show")));
        let gen = gtk::Button::new();
        gen.set_child(Some(&icons::image("key", 16)));
        gen.set_tooltip_text(Some(&tr("dbusers.generate")));
        let copy = gtk::Button::new();
        copy.set_child(Some(&icons::image("copy", 16)));
        copy.set_tooltip_text(Some(&tr("common.copy")));
        copy.set_sensitive(false);
        root.append(&entry);
        root.append(&eye);
        root.append(&gen);
        root.append(&copy);
        let f = Rc::new(PasswordField { root, entry: entry.clone(), eye: eye.clone() });
        {
            let e = entry.clone();
            eye.connect_toggled(move |b| {
                let shown = b.is_active();
                e.set_visibility(shown);
                b.set_child(Some(&icons::image(if shown { "eye-off" } else { "eye" }, 16)));
                b.set_tooltip_text(Some(&tr(if shown { "dbusers.hide" } else { "dbusers.show" })));
            });
        }
        {
            let w = Rc::downgrade(&f);
            gen.connect_clicked(move |_| {
                if let Some(f) = w.upgrade() {
                    f.entry.set_text(&generate(len));
                    f.eye.set_active(true);
                }
            });
        }
        {
            let e = entry.clone();
            copy.connect_clicked(move |_| {
                let t = e.text().to_string();
                if !t.is_empty() {
                    util::copy_text(&t);
                    util::toast_info(&tr("common.copied"));
                }
            });
        }
        {
            let c = copy.clone();
            entry.connect_changed(move |e| c.set_sensitive(!e.text().is_empty()));
        }
        f
    }

    pub fn text(&self) -> String {
        self.entry.text().to_string()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn generated_passwords() {
        for _ in 0..20 {
            let p = generate(20);
            assert_eq!(p.chars().count(), 20);
            assert!(p.chars().any(|c| UPPER.contains(c)));
            assert!(p.chars().any(|c| LOWER.contains(c)));
            assert!(p.chars().any(|c| DIGIT.contains(c)));
            assert!(p.chars().any(|c| SYMBOL.contains(c)));
        }
    }
}
