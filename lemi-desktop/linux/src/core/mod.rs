//! 与公共核心打交道的部分：RPC、文案、图标、颜色表、字体度量、数据结构与全局状态。

pub mod api;
pub mod ctx;
pub mod icons;
pub mod metrics;
pub mod model;
pub mod palette;
pub mod rpc;
pub mod strings;

pub use strings::tr;
