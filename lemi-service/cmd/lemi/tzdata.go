package main

// 内嵌 IANA 时区库（约 450 KB）：Windows 没有系统时区库，本机内核与服务器版在 Windows 上也要认 Asia/Shanghai 这样的时区名
// （定时备份、健康检查、智能体定时任务的时区设置，以及客户端 core.hello 的 timezone）。其他系统照旧优先用系统的时区库，
// 找不到时才用内嵌的这一份。
import _ "time/tzdata"
