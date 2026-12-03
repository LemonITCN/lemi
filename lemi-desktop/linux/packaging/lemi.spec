# Lemi Linux 客户端的 RPM 描述。只打包 lemi-desktop/scripts/build-linux.sh 组装好的文件，不在这里编译：
# rpmbuild -bb --target <架构> --define "_topdir <目录>" --define "lemi_root <组装目录>" lemi.spec
# @VERSION@ 由构建脚本替换（RPM 版本号不能带 -，预发布后缀写成 ~，例如 0.2.0~beta.1）。

Name:           lemi
Version:        @VERSION@
Release:        1
Summary:        Manage databases and backups, with an AI assistant
License:        MIT
URL:            https://github.com/LemonITCN/lemi
# 依赖由下面手写（界面只链接 GTK 4、GtkSourceView 5 及其依赖；核心 lemi-core 是静态链接的 Go 程序）
AutoReqProv:    no
Requires:       gtk4 >= 4.6
Requires:       gtksourceview5 >= 5.4

# 文件已经编译、剥离过：不生成 debuginfo，不跑发行版的后处理脚本
%global debug_package %{nil}
%global _build_id_links none
%global __os_install_post %{nil}

%description
Lemi is a database workbench with a native SQL console, spreadsheet-style
data editing, a table designer, ER diagrams, import and export, scheduled
backups and an AI assistant that works inside your workspace.

%install
mkdir -p %{buildroot}
cp -a %{lemi_root}/. %{buildroot}/

%files
/opt/lemi
/usr/bin/lemi
/usr/share/applications/cn.lemonit.Lemi.desktop
/usr/share/metainfo/cn.lemonit.Lemi.metainfo.xml
/usr/share/icons/hicolor/*/apps/cn.lemonit.Lemi.*
%license /usr/share/doc/lemi/copyright
