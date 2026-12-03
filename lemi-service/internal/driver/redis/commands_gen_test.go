package redis

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 前端命令表 lemi-console/src/drivers/redis/commands.ts 由这里生成：
//
//	cd lemi-service && LEMI_REDIS_GEN_TS=1 go test ./internal/driver/redis -run TestCommandsTS
//
// 不带环境变量时检查文件与命令表一致（改了命令表忘了重新生成会失败）。

const tsHeader = `// Redis 命令表：由 lemi-service/internal/driver/redis/commands.go 生成，不要手改。
// 重新生成：cd lemi-service && LEMI_REDIS_GEN_TS=1 go test ./internal/driver/redis -run TestCommandsTS
// 前端只用来做命令名补全、着色、参数提示与危险标记；分类与执行以服务端为准。

export interface RedisCommandDef {
  /** 大写，带子命令的写成 'CONFIG GET' */
  name: string
  /** 参数写法（不含命令名），如 'key field value [field value ...]' */
  args: string
  /** string | bitmap | hyperloglog | hash | list | set | zset | stream | generic | geo | pubsub | transactions | scripting | connection | server | cluster | json | search | timeseries | bloom | vectorset */
  group: string
  /** read | dml | ddl | admin | tx | session */
  kind: string
  /** '' | 'dangerous' | 'confirm' | 'forbidden' */
  danger: string
  summary: string
  summary_en: string
}

export const REDIS_COMMANDS: RedisCommandDef[] = [
`

func generateCommandsTS() []byte {
	var b bytes.Buffer
	b.WriteString(tsHeader)
	for _, cm := range Commands() {
		row := map[string]string{"name": cm.Name, "args": cm.Args, "group": cm.Group, "kind": cm.Kind, "danger": cm.Danger, "summary": cm.Summary, "summary_en": cm.SummaryEN}
		// 固定字段顺序
		b.WriteString("  {")
		for i, k := range []string{"name", "args", "group", "kind", "danger", "summary", "summary_en"} {
			if i > 0 {
				b.WriteString(", ")
			}
			v, _ := json.Marshal(row[k])
			b.WriteString(k + ": " + string(v))
		}
		b.WriteString("},\n")
	}
	b.WriteString("]\n")
	return b.Bytes()
}

func TestCommandsTS(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "lemi-console", "src", "drivers", "redis", "commands.ts")
	want := generateCommandsTS()
	if os.Getenv("LEMI_REDIS_GEN_TS") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skip("没有前端工程")
	}
	if err != nil {
		t.Fatal(err)
	}
	// Windows 上 git 可能按 CRLF 检出前端文件：比较前统一成 LF
	got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(got, want) {
		t.Fatal("前端命令表与 commands.go 不一致，请运行：LEMI_REDIS_GEN_TS=1 go test ./internal/driver/redis -run TestCommandsTS")
	}
}

func TestCommandTable(t *testing.T) {
	groups := map[string]bool{gString: true, gBitmap: true, gHLL: true, gHash: true, gList: true, gSet: true, gZSet: true, gStream: true, gGeneric: true,
		gGeo: true, gPubSub: true, gTx: true, gScript: true, gConn: true, gServer: true, gCluster: true, gJSON: true, gSearch: true, gTimeSeries: true, gBloom: true, gVector: true}
	kinds := map[string]bool{kRead: true, kDML: true, kDDL: true, kAdmin: true, kTx: true, kSession: true}
	if len(Commands()) < 300 {
		t.Fatalf("命令表只有 %d 条", len(Commands()))
	}
	for i, cm := range Commands() {
		if i > 0 && Commands()[i-1].Name >= cm.Name {
			t.Fatalf("没有排序：%s", cm.Name)
		}
		if !groups[cm.Group] || !kinds[cm.Kind] || cm.Summary == "" || cm.SummaryEN == "" {
			t.Fatalf("命令表项不完整：%+v", cm)
		}
		if (cm.Danger == "") != (cm.Reason == "") {
			t.Fatalf("危险等级与原因要同时给：%s", cm.Name)
		}
		if p := commands[cm.Name]; p == nil || p.Name != cm.Name {
			t.Fatalf("索引不对：%s", cm.Name)
		}
	}
}
