package elasticsearch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
)

// 备份方式 lemi（docs/drivers/elasticsearch.md §11、docs/drivers.md §12.10）。

// DriverID 是驱动 ID（与驱动包一致；这里不导入驱动包，避免成环）。
const DriverID = "elasticsearch"

// DB 是固定的库名。
const DB = "_"

func init() {
	backup.RegisterKit(&backup.Kit{
		Driver:          DriverID,
		Methods:         []backup.Method{method{}},
		SelectDatabases: false,
		Scope: func(ctx context.Context, env *backup.Env, selected []string) ([]string, error) {
			return []string{DB}, nil
		},
		Mapping:          mapping,
		Precheck:         precheck,
		VerifyConnection: true,
	})
}

type method struct{}

func (method) Info() backup.MethodInfo {
	return backup.MethodInfo{ID: "lemi", Ext: ".lemies", PlainContentType: "application/x-tar"}
}

func (method) Available(ctx context.Context, env *backup.Env) backup.Availability {
	return backup.Availability{Available: true, Default: true}
}

// requester 取环境里的数据源（驱动的连接实现 esapi.Requester）。
func requester(ctx context.Context, env *backup.Env) (esapi.Requester, error) {
	ds, err := env.DataSource(ctx)
	if err != nil {
		return nil, err
	}
	r, ok := ds.(esapi.Requester)
	if !ok {
		return nil, errors.New("连接不是 Elasticsearch / OpenSearch")
	}
	return r, nil
}

func (method) Backup(ctx context.Context, env *backup.Env, w io.Writer, out *backup.Produced) error {
	r, err := requester(ctx, env)
	if err != nil {
		return err
	}
	showHidden := false
	if p, err := env.Params(); err == nil {
		switch v := p["show_hidden"].(type) {
		case bool:
			showHidden = v
		case string:
			showHidden = v == "true"
		}
	}
	env.Progress.Phase("running")
	res, err := Export(ctx, r, w, ExportOptions{ShowHidden: showHidden, Progress: func(name string, done, total int, docs int) {
		env.Progress.Table(DB, name)
		env.Progress.Tables(done, total)
		env.Progress.AddRows(int64(docs))
	}})
	if err != nil {
		return err
	}
	out.Tool = Tool
	out.HashAlgorithm = esapi.HashAlgorithm
	out.Databases = manifestOf(res)
	out.Warnings = append(out.Warnings, res.Summary.Warnings...)
	return nil
}

func (method) Restorers() []backup.Restorer { return []backup.Restorer{restorer{}} }

type restorer struct{}

func (restorer) ID() string { return "lemi" }

// Name 界面上的名称（GET /backups/methods 的 restore_methods）。
func (restorer) Name() (string, string) { return "Lemi 自研导入器", "Lemi importer" }

// CanRename 能按映射给索引、数据流与别名改名（模板按原名，其中写明的索引名随映射改写）。
func (restorer) CanRename() bool { return true }
func (restorer) Available(ctx context.Context, env *backup.Env) (bool, string) {
	return true, ""
}

func (restorer) Restore(ctx context.Context, env *backup.RestoreEnv, src io.Reader) (map[string]any, error) {
	r, err := requester(ctx, &env.Env)
	if err != nil {
		return nil, err
	}
	// 引擎已经按 Kit.Mapping 规范化过；这里再对照备份清单检查一遍（导入时还会对照包头检查）
	man, err := manifestOfRun(env.Run)
	if err != nil {
		return nil, err
	}
	if _, err := objectsOfManifest(man).resolve(env.Mapping, true); err != nil {
		return nil, err
	}
	env.Progress.Phase("running")
	st, err := Import(ctx, r, src, ImportOptions{Overwrite: true, Mapping: env.Mapping, Progress: func(name string, docs, failed int64) {
		env.Progress.Table(DB, name)
		env.Progress.Rows(docs)
		env.Progress.Statements(docs, failed)
	}})
	out := map[string]any{"indices": st.Indices, "data_streams": st.DataStreams, "templates": st.Templates, "documents": st.Docs, "failed": st.Failed}
	if len(st.Errors) > 0 {
		out["errors"] = st.Errors
	}
	return out, err
}

// Verify 还原到校验连接上的 lemi_verify_<随机>_<名>，比对文档数与内容哈希，结束时一定删除临时索引。
func (method) Verify(ctx context.Context, env *backup.VerifyEnv, src io.Reader, res *backup.VerifyResult) error {
	if env.Target == nil {
		return errors.New("还原校验需要一个 Elasticsearch 校验连接（在备份设置里指定）")
	}
	r, err := requester(ctx, &env.Env)
	if err != nil {
		return err
	}
	res.Method = "lemi"
	res.Connection = env.Target.Name
	res.HashChecked = true
	tag := strings.ToLower(ids.RandomToken(8))
	st, ierr := Import(ctx, r, src, ImportOptions{VerifyMode: true, Rename: func(n string) string { return VerifyName(tag, n) }})
	created := append([]string(nil), st.Created...)
	res.TempDatabases = created
	defer func() {
		errs := DeleteIndices(ctx, r, created)
		res.TempDBDropped = len(errs) == 0
		res.TempDropErrors = errs
	}()
	if ierr != nil {
		return fmt.Errorf("还原到校验连接失败：%w", ierr)
	}
	for _, d := range env.Manifest.Databases {
		// 只有索引与数据流有文档；别名与模板只列了名称
		if d.Name != DB && d.Name != manifestDB(KindDataStream) {
			continue
		}
		for _, t := range d.Tables {
			res.TablesChecked++
			m := backup.Mismatch{Database: d.Name, Table: t.Name, ExpectedRows: t.Rows, ExpectedHash: t.Hash}
			n, h, err := HashOf(ctx, r, VerifyName(tag, t.Name))
			res.RowsChecked += n
			m.GotRows, m.GotHash = n, h
			if err != nil {
				m.Error = err.Error()
				res.Mismatches = append(res.Mismatches, m)
				continue
			}
			if n != t.Rows || (t.Hash != "" && h != t.Hash) {
				res.Mismatches = append(res.Mismatches, m)
			}
		}
	}
	return nil
}
