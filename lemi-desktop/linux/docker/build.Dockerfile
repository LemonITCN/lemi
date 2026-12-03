# Lemi Linux 客户端的构建与自测镜像（镜像名 lemi-gtk-build）。
#
# 本机（macOS）没有 GTK，Linux 界面一律在这个镜像里编译、打包与离屏自测：
#   Ubuntu 22.04 + GTK 4.6 / GtkSourceView 5.4 开发包 + Rust 工具链 + Xvfb + D-Bus + 中文字体。
# 用 22.04 而不是更新的系统：GTK 4.6 / GtkSourceView 5.4 正好是客户端要求的最低版本（编译期就能发现用了新接口），
# glibc 2.35 编出来的程序在 Ubuntu 22.04+、Debian 12+、Fedora 36+ 上都能运行（在 24.04 上编会引用 GLIBC_2.39）。
#
# 镜像源：apt 用阿里云，rustup 用清华，crates 用 rsproxy（cargo 配置写在镜像里，源名 mirror）。
# 网络受限时可用构建参数换源（例如经宿主机的下载中转）：
#   APT_MIRROR     apt 源前缀（替换 http://ports.ubuntu.com 等），默认 https://mirrors.aliyun.com
#   RUSTUP_MIRROR  rustup 源，默认 https://mirrors.tuna.tsinghua.edu.cn/rustup
#   CARGO_REGISTRY crates 源（sparse 索引地址），默认 rsproxy；设为空串用 crates.io
# 构建完成后镜像里的 apt 源一律写回阿里云 HTTPS，不留构建时的临时地址。
FROM docker.1panel.live/library/ubuntu:22.04

ARG APT_MIRROR=https://mirrors.aliyun.com
ARG RUSTUP_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/rustup
ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

RUN set -eux; \
    src=/etc/apt/sources.list; \
    cp "$src" /tmp/orig.sources; \
    use() { sed -e "s@http://ports.ubuntu.com@$1@g" -e "s@http://archive.ubuntu.com@$1@g" -e "s@http://security.ubuntu.com@$1@g" /tmp/orig.sources > "$src"; }; \
    case "$APT_MIRROR" in \
      https://*) \
        # 基础镜像没有 CA 证书：先只用明文 HTTP 取 main 装上 ca-certificates，再换成 HTTPS
        boot="$(echo "$APT_MIRROR" | sed 's@^https://@http://@')"; \
        use "$boot"; \
        grep -E '^deb .* jammy main' "$src" | head -n1 > /tmp/main.list; \
        cp /tmp/main.list "$src"; \
        apt-get update; \
        apt-get install -y --no-install-recommends ca-certificates; \
        ;; \
    esac; \
    use "$APT_MIRROR"; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      ca-certificates build-essential pkg-config curl git file xz-utils \
      libgtk-4-dev libgtksourceview-5-dev \
      xvfb xauth dbus dbus-x11 at-spi2-core \
      fonts-noto-cjk fonts-dejavu-core \
      librsvg2-bin dpkg-dev fakeroot rpm; \
    use "https://mirrors.aliyun.com"; \
    rm -f /tmp/orig.sources; \
    rm -rf /var/lib/apt/lists/*

ENV RUSTUP_HOME=/usr/local/rustup \
    CARGO_HOME=/usr/local/cargo \
    PATH=/usr/local/cargo/bin:$PATH

# rustup-init 直接从镜像站取对应架构的二进制（不经 sh.rustup.rs）
RUN set -eux; \
    export RUSTUP_DIST_SERVER="$RUSTUP_MIRROR" RUSTUP_UPDATE_ROOT="$RUSTUP_MIRROR/rustup"; \
    arch="$(uname -m)"; \
    curl -fsSL -o /tmp/rustup-init "${RUSTUP_UPDATE_ROOT}/dist/${arch}-unknown-linux-gnu/rustup-init"; \
    chmod +x /tmp/rustup-init; \
    /tmp/rustup-init -y --no-modify-path --profile minimal --default-toolchain stable -c clippy; \
    rm /tmp/rustup-init; \
    rustc --version; cargo --version

ENV RUSTUP_DIST_SERVER=https://mirrors.tuna.tsinghua.edu.cn/rustup \
    RUSTUP_UPDATE_ROOT=https://mirrors.tuna.tsinghua.edu.cn/rustup/rustup

# crates 源：默认 rsproxy；构建参数 CARGO_REGISTRY 设为空串时直接用 crates.io（例如海外的 CI）
ARG CARGO_REGISTRY=sparse+https://rsproxy.cn/index/
RUN mkdir -p "$CARGO_HOME" && \
    if [ -n "$CARGO_REGISTRY" ]; then printf '%s\n' \
      '[source.crates-io]' \
      'replace-with = "mirror"' \
      '[source.mirror]' \
      "registry = \"$CARGO_REGISTRY\"" \
      '[net]' \
      'git-fetch-with-cli = true' \
      > "$CARGO_HOME/config.toml"; fi

WORKDIR /src
