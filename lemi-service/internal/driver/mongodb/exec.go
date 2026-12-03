package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// 把解析好的 shell 语句翻译成数据库命令执行（docs/drivers/mongodb.md §5）。

// op 是一次执行的上下文。
type op struct {
	s     *session
	st    *mshell.Stmt
	db    string
	first int
	args  []any // 第一个方法的参数（已转成 BSON）
}

func (o *op) arg(i int) any {
	if i < len(o.args) {
		return o.args[i]
	}
	return nil
}

func callArgs(c mshell.Call) ([]any, error) {
	out := make([]any, len(c.Args))
	for i, a := range c.Args {
		v, err := mshell.ToBSON(a)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// ---------------- 参数取值 ----------------

func asDoc(v any, what string) (bson.D, error) {
	switch x := v.(type) {
	case nil:
		return bson.D{}, nil
	case bson.D:
		return x, nil
	}
	return nil, fmt.Errorf("%s应该是对象", what)
}

func optDoc(v any, what string) (bson.D, error) {
	if v == nil {
		return nil, nil
	}
	return asDoc(v, what)
}

func asArray(v any, what string) (bson.A, error) {
	if a, ok := v.(bson.A); ok {
		return a, nil
	}
	return nil, fmt.Errorf("%s应该是数组", what)
}

func asInt(v any, what string) (int64, error) {
	switch x := v.(type) {
	case int32:
		return int64(x), nil
	case int64:
		return x, nil
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), nil
		}
	}
	return 0, fmt.Errorf("%s应该是整数", what)
}

func asString(v any, what string) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return "", fmt.Errorf("%s应该是字符串", what)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int32:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case nil:
		return false
	}
	return true
}

func get(d bson.D, k string) (any, bool) {
	for _, e := range d {
		if e.Key == k {
			return e.Value, true
		}
	}
	return nil, false
}

func without(d bson.D, keys ...string) bson.D {
	out := bson.D{}
	for _, e := range d {
		skip := false
		for _, k := range keys {
			if e.Key == k {
				skip = true
			}
		}
		if !skip {
			out = append(out, e)
		}
	}
	return out
}

func set(d bson.D, k string, v any) bson.D {
	for i, e := range d {
		if e.Key == k {
			d[i].Value = v
			return d
		}
	}
	return append(d, bson.E{Key: k, Value: v})
}

// hasOperators 文档的键是否全是 $ 操作符（更新文档）。
func hasOperators(d bson.D) bool {
	if len(d) == 0 {
		return false
	}
	for _, e := range d {
		if !strings.HasPrefix(e.Key, "$") {
			return false
		}
	}
	return true
}

// ---------------- 结果 ----------------

// docResult 命令结果（展示用 JSON）。
func docResult(raw bson.Raw) *driver.Result {
	return &driver.Result{Kind: driver.KindDoc, Doc: json.RawMessage(docJSON(raw, modeDisplay))}
}

// valueResult 任意 BSON 值作为 doc 结果。
func valueResult(v any) (*driver.Result, error) {
	rv, err := toRawValue(v)
	if err != nil {
		return nil, err
	}
	return &driver.Result{Kind: driver.KindDoc, Doc: json.RawMessage(rawJSON(rv, modeDisplay))}, nil
}

func textResult(s string) *driver.Result { return &driver.Result{Kind: driver.KindText, Text: s} }

func rawOf(d bson.D) bson.Raw {
	b, err := bson.Marshal(d)
	if err != nil {
		return nil
	}
	return b
}

// ---------------- 分派 ----------------

func (s *session) run(ctx context.Context, st *mshell.Stmt, info sqlclass.Info, first int) (*driver.Result, error) {
	switch st.Kind {
	case mshell.StmtUse:
		if s.InTx() {
			return nil, errors.New("事务进行中不能切换库，请先提交或回滚")
		}
		s.setDB(st.Arg)
		return &driver.Result{Kind: driver.KindExec, Text: "switched to db " + st.Arg}, nil
	case mshell.StmtCurrentDB:
		return textResult(s.Database(ctx)), nil
	case mshell.StmtTx:
		return s.tx(ctx, st.Arg)
	case mshell.StmtShow:
		return s.show(s.sctx(ctx), st.Arg, first)
	}
	db := s.Database(ctx)
	if st.HasDB {
		db = st.DB
	}
	o := &op{s: s, st: st, db: db, first: first}
	var err error
	if o.args, err = callArgs(st.Calls[0]); err != nil {
		return nil, err
	}
	sctx := s.sctx(ctx)
	switch st.Root {
	case "session":
		switch st.Method() {
		case "startTransaction":
			return s.tx(ctx, "BEGIN")
		case "commitTransaction":
			return s.tx(ctx, "COMMIT")
		case "abortTransaction":
			return s.tx(ctx, "ROLLBACK")
		}
		return nil, fmt.Errorf("不支持 session.%s()", st.Method())
	case "rs":
		return o.rs(sctx)
	case "sh":
		return o.sh(sctx)
	}
	if st.HasColl {
		return o.collMethod(sctx)
	}
	return o.dbMethod(sctx)
}

// tx 手动事务。
func (s *session) tx(ctx context.Context, what string) (*driver.Result, error) {
	switch what {
	case "BEGIN":
		if _, ok := s.c.topology(ctx); !ok {
			return nil, errors.New("单机 MongoDB 不支持事务（需要副本集或分片集群）")
		}
		if s.InTx() {
			return nil, errors.New("已经在事务里了")
		}
		if err := s.ms.StartTransaction(options.Transaction().SetReadPreference(readpref.Primary())); err != nil {
			return nil, err
		}
		s.state.Lock()
		s.inTx = true
		s.state.Unlock()
	case "COMMIT":
		if !s.InTx() {
			return nil, errors.New("当前没有进行中的事务")
		}
		err := s.ms.CommitTransaction(ctx)
		s.state.Lock()
		s.inTx = false
		s.state.Unlock()
		if err != nil {
			return nil, err
		}
	case "ROLLBACK":
		if !s.InTx() {
			return nil, errors.New("当前没有进行中的事务")
		}
		err := s.ms.AbortTransaction(ctx)
		s.state.Lock()
		s.inTx = false
		s.state.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return &driver.Result{Kind: driver.KindExec}, nil
}

// show dbs / collections / users / roles / profile
func (s *session) show(ctx context.Context, what string, first int) (*driver.Result, error) {
	db := s.Database(ctx)
	switch what {
	case "dbs":
		raw, err := s.c.db("admin").RunCommand(ctx, bson.D{{Key: "listDatabases", Value: 1}, {Key: "authorizedDatabases", Value: true}},
			options.RunCmd().SetReadPreference(s.readPref())).Raw()
		if err != nil {
			return nil, err
		}
		docs := arrayDocs(raw, "databases")
		return s.rowsResult(ctx, &sliceSource{docs: docs}, "", "", first)
	case "collections":
		cur, err := s.c.db(db).ListCollections(ctx, bson.D{}, options.ListCollections().SetAuthorizedCollections(true))
		if err != nil {
			return nil, err
		}
		var docs []bson.Raw
		for cur.Next(ctx) {
			var d bson.Raw = append(bson.Raw(nil), cur.Current...)
			name, _ := d.Lookup("name").StringValueOK()
			typ, _ := d.Lookup("type").StringValueOK()
			docs = append(docs, rawOf(bson.D{{Key: "name", Value: name}, {Key: "type", Value: typ}}))
		}
		_ = cur.Close(ctx)
		sort.Slice(docs, func(i, j int) bool {
			return docs[i].Lookup("name").StringValue() < docs[j].Lookup("name").StringValue()
		})
		return s.rowsResult(ctx, &sliceSource{docs: docs}, db, "", first)
	case "users":
		raw, err := s.c.db(db).RunCommand(ctx, bson.D{{Key: "usersInfo", Value: 1}}, options.RunCmd().SetReadPreference(s.readPref())).Raw()
		if err != nil {
			return nil, err
		}
		return s.rowsResult(ctx, &sliceSource{docs: arrayDocs(raw, "users")}, db, "", first)
	case "roles":
		raw, err := s.c.db(db).RunCommand(ctx, bson.D{{Key: "rolesInfo", Value: 1}, {Key: "showBuiltinRoles", Value: true}},
			options.RunCmd().SetReadPreference(s.readPref())).Raw()
		if err != nil {
			return nil, err
		}
		return s.rowsResult(ctx, &sliceSource{docs: arrayDocs(raw, "roles")}, db, "", first)
	case "profile":
		cur, err := s.c.db(db).RunCommandCursor(ctx, bson.D{{Key: "find", Value: "system.profile"}, {Key: "filter", Value: bson.D{{Key: "millis", Value: bson.D{{Key: "$gt", Value: 0}}}}},
			{Key: "sort", Value: bson.D{{Key: "$natural", Value: -1}}}, {Key: "limit", Value: 5}}, options.RunCmd().SetReadPreference(s.readPref()))
		if err != nil {
			return nil, err
		}
		return s.rowsResult(ctx, &cursorSource{cur: cur}, db, "system.profile", first)
	}
	return nil, fmt.Errorf("不支持 show %s", what)
}

// arrayDocs 取命令结果里一个数组字段的文档。
func arrayDocs(raw bson.Raw, key string) []bson.Raw {
	v, err := raw.LookupErr(key)
	if err != nil || v.Type != bson.TypeArray {
		return nil
	}
	vals, _ := bson.Raw(v.Value).Values()
	var out []bson.Raw
	for _, x := range vals {
		if d, ok := x.DocumentOK(); ok {
			out = append(out, append(bson.Raw(nil), d...))
		}
	}
	return out
}

// runRead 执行读命令（按会话读偏好）。
func (o *op) runRead(ctx context.Context, db string, cmd bson.D) (bson.Raw, error) {
	return o.s.c.db(db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(o.s.readPref())).Raw()
}

// runWrite 执行写命令（主节点）。
func (o *op) runWrite(ctx context.Context, db string, cmd bson.D) (bson.Raw, error) {
	return o.s.c.db(db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(readpref.Primary())).Raw()
}

// maxTime 会话超时换算成 maxTimeMS（0 = 不设）。
func (o *op) maxTime() int64 {
	if o.s.opts.Timeout > 0 {
		return int64(o.s.opts.Timeout) * 1000
	}
	return 0
}

// ---------------- 集合方法 ----------------

func (o *op) collMethod(ctx context.Context) (*driver.Result, error) {
	st := o.st
	coll := st.Coll
	m := st.Method()
	if !mshell.CollMethod(m) {
		return nil, fmt.Errorf("不支持集合方法 %s()", m)
	}
	switch m {
	case "find", "findOne":
		return o.find(ctx)
	case "aggregate":
		return o.aggregate(ctx)
	case "explain":
		return o.explainChain(ctx)
	}
	if len(st.Calls) > 1 {
		return nil, fmt.Errorf("%s() 后面不能再接方法", m)
	}
	switch m {
	case "countDocuments":
		filter, err := asDoc(o.arg(0), "过滤条件")
		if err != nil {
			return nil, err
		}
		optsDoc, err := optDoc(o.arg(1), "选项")
		if err != nil {
			return nil, err
		}
		n, err := o.countDocuments(ctx, coll, filter, optsDoc)
		if err != nil {
			return nil, err
		}
		return textResult(strconv.FormatInt(n, 10)), nil
	case "estimatedDocumentCount":
		raw, err := o.runRead(ctx, o.db, bson.D{{Key: "count", Value: coll}})
		if err != nil {
			return nil, err
		}
		return textResult(numText(raw.Lookup("n"))), nil
	case "count":
		cmd, err := o.countCmd(coll, o.arg(0), o.arg(1))
		if err != nil {
			return nil, err
		}
		raw, err := o.runRead(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		return textResult(numText(raw.Lookup("n"))), nil
	case "distinct":
		cmd, err := o.distinctCmd(coll, o.args)
		if err != nil {
			return nil, err
		}
		raw, err := o.runRead(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		v := raw.Lookup("values")
		return &driver.Result{Kind: driver.KindDoc, Doc: json.RawMessage(rawJSON(v, modeDisplay))}, nil
	case "getIndexes", "getIndexSpecs", "getIndices":
		cur, err := o.s.c.db(o.db).RunCommandCursor(ctx, bson.D{{Key: "listIndexes", Value: coll}}, options.RunCmd().SetReadPreference(o.s.readPref()))
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &cursorSource{cur: cur}, o.db, "", o.first)
	case "getIndexKeys":
		cur, err := o.s.c.db(o.db).RunCommandCursor(ctx, bson.D{{Key: "listIndexes", Value: coll}}, options.RunCmd().SetReadPreference(o.s.readPref()))
		if err != nil {
			return nil, err
		}
		keys := bson.A{}
		for cur.Next(ctx) {
			if k, err := cur.Current.LookupErr("key"); err == nil {
				keys = append(keys, bson.Raw(append([]byte(nil), k.Value...)))
			}
		}
		_ = cur.Close(ctx)
		return valueResult(keys)
	case "stats", "dataSize", "storageSize", "totalIndexSize", "totalSize":
		cmd := bson.D{{Key: "collStats", Value: coll}}
		if d, ok := o.arg(0).(bson.D); ok {
			if sc, ok := get(d, "scale"); ok {
				cmd = append(cmd, bson.E{Key: "scale", Value: sc})
			}
		} else if n, err := asInt(o.arg(0), ""); err == nil && n > 0 {
			cmd = append(cmd, bson.E{Key: "scale", Value: n})
		}
		raw, err := o.runRead(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		switch m {
		case "dataSize":
			return textResult(numText(raw.Lookup("size"))), nil
		case "storageSize":
			return textResult(numText(raw.Lookup("storageSize"))), nil
		case "totalIndexSize":
			return textResult(numText(raw.Lookup("totalIndexSize"))), nil
		case "totalSize":
			a, _ := raw.Lookup("storageSize").AsInt64OK()
			b, _ := raw.Lookup("totalIndexSize").AsInt64OK()
			return textResult(strconv.FormatInt(a+b, 10)), nil
		}
		return docResult(raw), nil
	case "isCapped":
		cur, err := o.s.c.db(o.db).ListCollections(ctx, bson.D{{Key: "name", Value: coll}})
		if err != nil {
			return nil, err
		}
		capped := false
		if cur.Next(ctx) {
			capped, _ = cur.Current.Lookup("options", "capped").BooleanOK()
		}
		_ = cur.Close(ctx)
		return textResult(strconv.FormatBool(capped)), nil
	case "latencyStats":
		hist := false
		if d, ok := o.arg(0).(bson.D); ok {
			if h, ok := get(d, "histograms"); ok {
				hist = truthy(h)
			}
		}
		cur, err := o.s.c.db(o.db).Collection(coll).Aggregate(ctx, bson.A{bson.D{{Key: "$collStats", Value: bson.D{{Key: "latencyStats", Value: bson.D{{Key: "histograms", Value: hist}}}}}}})
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &cursorSource{cur: cur}, o.db, "", o.first)
	case "getName":
		return textResult(coll), nil
	case "getFullName":
		return textResult(o.db + "." + coll), nil
	case "insertOne", "insertMany", "insert":
		return o.insert(ctx, m)
	case "updateOne", "updateMany", "update", "replaceOne":
		cmd, err := o.updateCmd(coll, m, o.args)
		if err != nil {
			return nil, err
		}
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		return updateReply(raw), nil
	case "deleteOne", "deleteMany", "remove":
		cmd, err := o.deleteCmd(coll, m, o.args)
		if err != nil {
			return nil, err
		}
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		n, _ := raw.Lookup("n").AsInt64OK()
		res, err := valueResult(bson.D{{Key: "acknowledged", Value: true}, {Key: "deletedCount", Value: n}})
		if err != nil {
			return nil, err
		}
		res.Affected = n
		return res, nil
	case "findOneAndUpdate", "findOneAndReplace", "findOneAndDelete", "findAndModify":
		cmd, err := o.findAndModifyCmd(coll, m, o.args)
		if err != nil {
			return nil, err
		}
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		v := raw.Lookup("value")
		n, _ := raw.Lookup("lastErrorObject", "n").AsInt64OK()
		res := &driver.Result{Kind: driver.KindDoc, Doc: json.RawMessage(rawJSON(v, modeDisplay)), Affected: n}
		return res, nil
	case "bulkWrite":
		return o.bulkWrite(ctx)
	case "createIndex", "ensureIndex", "createIndexes":
		cmd, err := createIndexesCmd(coll, m, o.args)
		if err != nil {
			return nil, err
		}
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "dropIndex", "dropIndexes":
		idx := o.arg(0)
		if m == "dropIndexes" && idx == nil {
			idx = "*"
		}
		if idx == nil {
			return nil, errors.New("dropIndex 需要索引名或索引键")
		}
		raw, err := o.runWrite(ctx, o.db, bson.D{{Key: "dropIndexes", Value: coll}, {Key: "index", Value: idx}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "hideIndex", "unhideIndex":
		spec := bson.D{}
		switch x := o.arg(0).(type) {
		case string:
			spec = append(spec, bson.E{Key: "name", Value: x})
		case bson.D:
			spec = append(spec, bson.E{Key: "keyPattern", Value: x})
		default:
			return nil, fmt.Errorf("%s 需要索引名或索引键", m)
		}
		spec = append(spec, bson.E{Key: "hidden", Value: m == "hideIndex"})
		raw, err := o.runWrite(ctx, o.db, bson.D{{Key: "collMod", Value: coll}, {Key: "index", Value: spec}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "drop":
		_, err := o.runWrite(ctx, o.db, bson.D{{Key: "drop", Value: coll}})
		if err != nil {
			var ce mongo.CommandError
			if errors.As(err, &ce) && ce.Code == 26 { // 集合不存在
				return textResult("false"), nil
			}
			return nil, err
		}
		return textResult("true"), nil
	case "renameCollection":
		to, err := asString(o.arg(0), "新集合名")
		if err != nil {
			return nil, err
		}
		if err := mshell.ValidCollName(to); err != nil {
			return nil, err
		}
		cmd := bson.D{{Key: "renameCollection", Value: o.db + "." + coll}, {Key: "to", Value: o.db + "." + to}}
		if truthy(o.arg(1)) {
			cmd = append(cmd, bson.E{Key: "dropTarget", Value: true})
		}
		raw, err := o.runWrite(ctx, "admin", cmd)
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "validate":
		cmd := bson.D{{Key: "validate", Value: coll}}
		if d, ok := o.arg(0).(bson.D); ok {
			cmd = append(cmd, d...)
		} else if b, ok := o.arg(0).(bool); ok && b {
			cmd = append(cmd, bson.E{Key: "full", Value: true})
		}
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "reIndex":
		raw, err := o.runWrite(ctx, o.db, bson.D{{Key: "reIndex", Value: coll}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	return nil, fmt.Errorf("不支持集合方法 %s()", m)
}

func numText(v bson.RawValue) string {
	switch v.Type {
	case bson.TypeInt32:
		return strconv.FormatInt(int64(v.Int32()), 10)
	case bson.TypeInt64:
		return strconv.FormatInt(v.Int64(), 10)
	case bson.TypeDouble:
		return mshell.JSNumberString(v.Double())
	case bson.TypeDecimal128:
		return v.Decimal128().String()
	}
	return "0"
}

// findSpec 是 find 与游标修饰拼出来的命令。
type findSpec struct {
	cmd        bson.D
	projection bson.D
	terminal   string // count | size | itcount | explain（最后一个修饰）
	verbosity  string
	readPref   *readpref.ReadPref
	userBatch  bool
	skipLimit  bool // count(true) 时计入 skip / limit
	one        bool
}

// findOptions 是 find 的第三个参数（与 find 命令的字段同名）与游标修饰允许的字段。
var findFields = map[string]bool{"sort": true, "skip": true, "limit": true, "projection": true, "hint": true, "collation": true,
	"comment": true, "maxTimeMS": true, "batchSize": true, "allowDiskUse": true, "min": true, "max": true, "returnKey": true,
	"showRecordId": true, "noCursorTimeout": true, "let": true, "readConcern": true, "singleBatch": true, "allowPartialResults": true,
	"tailable": false, "awaitData": false}

// buildFind 从 find / findOne 与后面的游标修饰拼出 find 命令。
func (o *op) buildFind(coll string) (*findSpec, error) {
	st := o.st
	calls := st.Calls
	start := 0
	if calls[0].Name == "explain" {
		start = 1
	}
	head := calls[start]
	args, err := callArgs(head)
	if err != nil {
		return nil, err
	}
	fs := &findSpec{one: head.Name == "findOne"}
	filter, err := asDoc(firstOf(args, 0), "过滤条件")
	if err != nil {
		return nil, err
	}
	cmd := bson.D{{Key: "find", Value: coll}, {Key: "filter", Value: filter}}
	if p := firstOf(args, 1); p != nil {
		pd, err := asDoc(p, "投影")
		if err != nil {
			return nil, err
		}
		if len(pd) > 0 {
			cmd = append(cmd, bson.E{Key: "projection", Value: pd})
			fs.projection = pd
		}
	}
	if opt := firstOf(args, 2); opt != nil {
		od, err := asDoc(opt, "选项")
		if err != nil {
			return nil, err
		}
		for _, e := range od {
			if !findFields[e.Key] {
				return nil, fmt.Errorf("find 不支持选项 %s", e.Key)
			}
			cmd = set(cmd, e.Key, e.Value)
			if e.Key == "projection" {
				pd, _ := e.Value.(bson.D)
				fs.projection = pd
			}
			if e.Key == "batchSize" {
				fs.userBatch = true
			}
		}
	}
	for i, c := range calls[start+1:] {
		last := start+1+i == len(calls)-1
		if !mshell.CursorMethod(c.Name) {
			return nil, fmt.Errorf("find() 后面不支持 %s()", c.Name)
		}
		if fs.one {
			return nil, errors.New("findOne() 后面不能再接方法")
		}
		a, err := callArgs(c)
		if err != nil {
			return nil, err
		}
		v := firstOf(a, 0)
		switch c.Name {
		case "sort", "min", "max", "collation":
			d, err := asDoc(v, c.Name+" 的参数")
			if err != nil {
				return nil, err
			}
			cmd = set(cmd, c.Name, d)
		case "projection", "project":
			d, err := asDoc(v, "投影")
			if err != nil {
				return nil, err
			}
			cmd = set(cmd, "projection", d)
			fs.projection = d
		case "limit", "skip", "batchSize", "maxTimeMS":
			n, err := asInt(v, c.Name+" 的参数")
			if err != nil {
				return nil, err
			}
			if c.Name == "limit" && n < 0 {
				n = -n
				cmd = set(cmd, "singleBatch", true)
			}
			cmd = set(cmd, c.Name, n)
			if c.Name == "batchSize" {
				fs.userBatch = true
			}
		case "hint":
			if v == nil {
				return nil, errors.New("hint 需要索引名或索引键")
			}
			cmd = set(cmd, "hint", v)
		case "comment":
			cmd = set(cmd, "comment", v)
		case "allowDiskUse":
			cmd = set(cmd, "allowDiskUse", v == nil || truthy(v))
		case "returnKey", "showRecordId":
			cmd = set(cmd, c.Name, v == nil || truthy(v))
		case "noCursorTimeout":
			cmd = set(cmd, "noCursorTimeout", true)
		case "readPref":
			mode, err := asString(v, "readPref 的参数")
			if err != nil {
				return nil, err
			}
			rp, err := readPrefOf(mode)
			if err != nil {
				return nil, err
			}
			fs.readPref = rp
		case "readConcern":
			level, err := asString(v, "readConcern 的参数")
			if err != nil {
				return nil, err
			}
			cmd = set(cmd, "readConcern", bson.D{{Key: "level", Value: level}})
		case "toArray", "pretty":
		case "count", "size", "itcount", "explain":
			if !last {
				return nil, fmt.Errorf("%s() 只能写在最后", c.Name)
			}
			fs.terminal = c.Name
			if c.Name == "count" && truthy(v) {
				fs.skipLimit = true
			}
			if c.Name == "explain" {
				fs.verbosity = verbosityOf(v)
			}
		}
	}
	if fs.one {
		cmd = set(cmd, "limit", int64(1))
		cmd = set(cmd, "singleBatch", true)
	}
	if calls[0].Name == "explain" {
		eargs, _ := callArgs(calls[0])
		fs.terminal = "explain"
		fs.verbosity = verbosityOf(firstOf(eargs, 0))
	}
	fs.cmd = cmd
	return fs, nil
}

func firstOf(a []any, i int) any {
	if i < len(a) {
		return a[i]
	}
	return nil
}

// verbosityOf explain 的详细程度：true 视为 allPlansExecution（与 mongosh 一致），默认 queryPlanner。
func verbosityOf(v any) string {
	switch x := v.(type) {
	case string:
		switch x {
		case "queryPlanner", "executionStats", "allPlansExecution":
			return x
		}
	case bool:
		if x {
			return "allPlansExecution"
		}
	}
	return "queryPlanner"
}

func (o *op) find(ctx context.Context) (*driver.Result, error) {
	coll := o.st.Coll
	fs, err := o.buildFind(coll)
	if err != nil {
		return nil, err
	}
	rp := o.s.readPref()
	if fs.readPref != nil && !o.s.InTx() {
		rp = fs.readPref
	}
	filter, _ := get(fs.cmd, "filter")
	switch fs.terminal {
	case "explain":
		return o.explain(ctx, fs.cmd, fs.verbosity)
	case "count", "size":
		cmd := bson.D{{Key: "count", Value: coll}, {Key: "query", Value: filter}}
		if fs.terminal == "size" || fs.skipLimit {
			for _, k := range []string{"skip", "limit"} {
				if v, ok := get(fs.cmd, k); ok {
					cmd = append(cmd, bson.E{Key: k, Value: v})
				}
			}
		}
		for _, k := range []string{"hint", "collation", "maxTimeMS", "comment"} {
			if v, ok := get(fs.cmd, k); ok {
				cmd = append(cmd, bson.E{Key: k, Value: v})
			}
		}
		raw, err := o.s.c.db(o.db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(rp)).Raw()
		if err != nil {
			return nil, err
		}
		return textResult(numText(raw.Lookup("n"))), nil
	case "itcount":
		pipeline := bson.A{bson.D{{Key: "$match", Value: filter}}}
		if v, ok := get(fs.cmd, "skip"); ok {
			pipeline = append(pipeline, bson.D{{Key: "$skip", Value: v}})
		}
		if v, ok := get(fs.cmd, "limit"); ok {
			pipeline = append(pipeline, bson.D{{Key: "$limit", Value: v}})
		}
		pipeline = append(pipeline, bson.D{{Key: "$count", Value: "n"}})
		cur, err := o.s.c.db(o.db).RunCommandCursor(ctx, bson.D{{Key: "aggregate", Value: coll}, {Key: "pipeline", Value: pipeline}, {Key: "cursor", Value: bson.D{}}},
			options.RunCmd().SetReadPreference(rp))
		if err != nil {
			return nil, err
		}
		n := "0"
		if cur.Next(ctx) {
			n = numText(cur.Current.Lookup("n"))
		}
		_ = cur.Close(ctx)
		return textResult(n), nil
	}
	cmd := fs.cmd
	if _, ok := get(cmd, "maxTimeMS"); !ok && o.maxTime() > 0 {
		cmd = append(cmd, bson.E{Key: "maxTimeMS", Value: o.maxTime()})
	}
	if !fs.userBatch && o.first > 0 && !fs.one {
		b := o.first
		if lim, ok := get(cmd, "limit"); ok {
			if n, err := asInt(lim, ""); err == nil && n > 0 && n < int64(b) {
				b = int(n)
			}
		}
		cmd = append(cmd, bson.E{Key: "batchSize", Value: b})
	}
	cur, err := o.s.c.db(o.db).RunCommandCursor(ctx, cmd, options.RunCmd().SetReadPreference(rp))
	if err != nil {
		return nil, err
	}
	res, err := o.s.rowsResult(ctx, &cursorSource{cur: cur}, o.db, coll, o.first)
	if err != nil {
		return nil, err
	}
	res.Editable = o.editable(ctx, coll, fs.projection, fs.cmd)
	return res, nil
}

// editable find 的结果能否在表格里直接改：普通集合、读写会话、投影只是包含或排除字段且没有排除 _id。
func (o *op) editable(ctx context.Context, coll string, projection bson.D, cmd bson.D) *driver.Editable {
	no := func(why string) *driver.Editable { return &driver.Editable{OK: false, Reason: why} }
	if o.s.opts.ReadOnly {
		return no("当前是只读会话")
	}
	if strings.HasPrefix(coll, "system.") {
		return no("系统集合不能直接修改")
	}
	for _, k := range []string{"returnKey", "showRecordId"} {
		if v, ok := get(cmd, k); ok && truthy(v) {
			return no("结果不是原始文档")
		}
	}
	for _, e := range projection {
		switch v := e.Value.(type) {
		case int32, int64, float64, bool:
			if e.Key == "_id" && !truthy(v) {
				return no("投影里排除了 _id")
			}
		default:
			return no("投影里有计算出来的字段")
		}
		if strings.HasPrefix(e.Key, "$") {
			return no("投影里有计算出来的字段")
		}
	}
	if o.s.isView(ctx, o.db, coll) {
		return no("视图不能直接修改")
	}
	return &driver.Editable{OK: true, Database: o.db, Table: coll, Key: []string{"_id"}}
}

// isView 集合是不是视图（会话内缓存）。
func (s *session) isView(ctx context.Context, db, coll string) bool {
	key := db + "." + coll
	s.state.Lock()
	v, ok := s.views[key]
	s.state.Unlock()
	if ok {
		return v
	}
	view := false
	cur, err := s.c.db(db).ListCollections(ctx, bson.D{{Key: "name", Value: coll}})
	if err == nil {
		if cur.Next(ctx) {
			t, _ := cur.Current.Lookup("type").StringValueOK()
			view = t == "view"
		}
		_ = cur.Close(ctx)
	}
	s.state.Lock()
	s.views[key] = view
	s.state.Unlock()
	return view
}

// aggregateCmd 从 aggregate(pipeline, options) 拼出命令；返回是否写（$out / $merge）。
func (o *op) aggregateCmd(coll any, args []any) (bson.D, bool, error) {
	pipeline, err := asArray(firstOf(args, 0), "聚合管道")
	if err != nil {
		return nil, false, err
	}
	cmd := bson.D{{Key: "aggregate", Value: coll}, {Key: "pipeline", Value: pipeline}}
	cursor := bson.D{}
	if opt := firstOf(args, 1); opt != nil {
		od, err := asDoc(opt, "选项")
		if err != nil {
			return nil, false, err
		}
		for _, e := range od {
			switch e.Key {
			case "batchSize":
				cursor = set(cursor, "batchSize", e.Value)
			case "cursor":
				if d, ok := e.Value.(bson.D); ok {
					cursor = d
				}
			default:
				cmd = set(cmd, e.Key, e.Value)
			}
		}
	}
	writes := false
	for _, st := range pipeline {
		if d, ok := st.(bson.D); ok && len(d) == 1 && (d[0].Key == "$out" || d[0].Key == "$merge") {
			writes = true
		}
	}
	if _, ok := get(cmd, "explain"); !ok {
		cmd = append(cmd, bson.E{Key: "cursor", Value: cursor})
	}
	return cmd, writes, nil
}

func (o *op) aggregate(ctx context.Context) (*driver.Result, error) {
	coll := o.st.Coll
	cmd, writes, err := o.aggregateCmd(coll, o.args)
	if err != nil {
		return nil, err
	}
	for _, c := range o.st.Calls[1:] {
		if !mshell.AggCursorMethod(c.Name) {
			return nil, fmt.Errorf("aggregate() 后面不支持 %s()", c.Name)
		}
		a, err := callArgs(c)
		if err != nil {
			return nil, err
		}
		switch c.Name {
		case "batchSize":
			cur, _ := get(cmd, "cursor")
			cd, _ := cur.(bson.D)
			cmd = set(cmd, "cursor", set(cd, "batchSize", firstOf(a, 0)))
		case "maxTimeMS", "comment":
			cmd = set(cmd, c.Name, firstOf(a, 0))
		}
	}
	return o.runAggregate(ctx, o.db, cmd, writes, coll)
}

func (o *op) runAggregate(ctx context.Context, db string, cmd bson.D, writes bool, coll string) (*driver.Result, error) {
	rp := o.s.readPref()
	if writes {
		rp = readpref.Primary()
	}
	if v, ok := get(cmd, "explain"); ok && truthy(v) {
		raw, err := o.s.c.db(db).RunCommand(ctx, cmd, options.RunCmd().SetReadPreference(rp)).Raw()
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	if _, ok := get(cmd, "maxTimeMS"); !ok && o.maxTime() > 0 {
		cmd = append(cmd, bson.E{Key: "maxTimeMS", Value: o.maxTime()})
	}
	cur, err := o.s.c.db(db).RunCommandCursor(ctx, cmd, options.RunCmd().SetReadPreference(rp))
	if err != nil {
		return nil, err
	}
	return o.s.rowsResult(ctx, &cursorSource{cur: cur}, db, "", o.first)
}

// explain 把命令包成 explain 执行，结果为 doc。
func (o *op) explain(ctx context.Context, cmd bson.D, verbosity string) (*driver.Result, error) {
	raw, err := o.runRead(ctx, o.db, bson.D{{Key: "explain", Value: cmd}, {Key: "verbosity", Value: verbosity}})
	if err != nil {
		return nil, err
	}
	return docResult(raw), nil
}

// explainCmd 把可解释的语句翻译成被解释的命令（db.c.explain().x(…)、x(…).explain() 与执行计划按钮共用）。
func (o *op) explainCmd(st *mshell.Stmt) (bson.D, string, error) {
	coll := st.Coll
	calls := st.Calls
	verbosity := "queryPlanner"
	if calls[0].Name == "explain" {
		a, err := callArgs(calls[0])
		if err != nil {
			return nil, "", err
		}
		verbosity = verbosityOf(firstOf(a, 0))
		if len(calls) < 2 {
			return nil, "", errors.New("explain() 后面要接要分析的方法，例如 db.c.explain().find({…})")
		}
		calls = calls[1:]
	}
	name := calls[0].Name
	if !mshell.Explainable(name) {
		return nil, "", fmt.Errorf("不能分析 %s()（可以分析 find、aggregate、count、distinct 与增删改）", name)
	}
	args, err := callArgs(calls[0])
	if err != nil {
		return nil, "", err
	}
	switch name {
	case "find", "findOne":
		fs, err := o.buildFind(coll)
		if err != nil {
			return nil, "", err
		}
		if fs.verbosity != "" && fs.terminal == "explain" {
			verbosity = fs.verbosity
		}
		return fs.cmd, verbosity, nil
	case "aggregate":
		if len(calls) > 1 {
			return nil, "", errors.New("aggregate() 后面不能再接方法")
		}
		cmd, _, err := o.aggregateCmd(coll, args)
		return without(cmd, "explain"), verbosity, err
	case "count":
		cmd, err := o.countCmd(coll, firstOf(args, 0), firstOf(args, 1))
		return cmd, verbosity, err
	case "countDocuments":
		filter, err := asDoc(firstOf(args, 0), "过滤条件")
		if err != nil {
			return nil, "", err
		}
		return bson.D{{Key: "count", Value: coll}, {Key: "query", Value: filter}}, verbosity, nil
	case "distinct":
		cmd, err := o.distinctCmd(coll, args)
		return cmd, verbosity, err
	case "deleteOne", "deleteMany", "remove":
		cmd, err := o.deleteCmd(coll, name, args)
		return cmd, verbosity, err
	case "updateOne", "updateMany", "update", "replaceOne":
		cmd, err := o.updateCmd(coll, name, args)
		return cmd, verbosity, err
	case "findOneAndUpdate", "findOneAndReplace", "findOneAndDelete", "findAndModify":
		cmd, err := o.findAndModifyCmd(coll, name, args)
		return cmd, verbosity, err
	}
	return nil, "", fmt.Errorf("不能分析 %s()", name)
}

// explainChain db.c.explain(verbosity).find(…) 等。
func (o *op) explainChain(ctx context.Context) (*driver.Result, error) {
	cmd, verbosity, err := o.explainCmd(o.st)
	if err != nil {
		return nil, err
	}
	return o.explain(ctx, cmd, verbosity)
}

// Explain 实现 driver.Explainer：执行计划按钮（executionStats；写命令的 explain 不会写数据）。
func (s *session) Explain(ctx context.Context, stmt string) (string, *driver.Result, error) {
	if !s.mu.TryLock() {
		return "", nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	st, err := mshell.Parse(stmt)
	if err != nil {
		return "", nil, err
	}
	if st.Kind != mshell.StmtCall || !st.HasColl {
		return "", nil, errors.New("只能分析集合上的 find、aggregate、count、distinct 与增删改")
	}
	if why := mshell.ClassifyStmt(st).Forbidden; why != "" {
		return "", nil, errors.New("出于安全原因，Lemi 不执行这条命令：" + why)
	}
	db := s.Database(ctx)
	if st.HasDB {
		db = st.DB
	}
	o := &op{s: s, st: st, db: db}
	cmd, _, err := o.explainCmd(st)
	if err != nil {
		return "", nil, err
	}
	ectx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	if s.opts.Timeout > 0 {
		t := time.AfterFunc(timeoutOf(s.opts.Timeout), cancel)
		defer t.Stop()
	}
	raw, err := o.runRead(s.sctx(ectx), db, bson.D{{Key: "explain", Value: cmd}, {Key: "verbosity", Value: "executionStats"}})
	if err != nil {
		return "", nil, s.c.clean(err)
	}
	res := &driver.Result{Statement: stmt, Kind: driver.KindRows, Columns: []driver.Column{{Name: "plan", Kind: "json"}},
		Rows: [][]any{{string(docJSON(raw, modeDisplay))}}}
	return "json", res, nil
}

func (o *op) countCmd(coll string, filterV, optV any) (bson.D, error) {
	filter, err := asDoc(filterV, "过滤条件")
	if err != nil {
		return nil, err
	}
	cmd := bson.D{{Key: "count", Value: coll}, {Key: "query", Value: filter}}
	if optV != nil {
		od, err := asDoc(optV, "选项")
		if err != nil {
			return nil, err
		}
		cmd = append(cmd, od...)
	}
	return cmd, nil
}

func (o *op) countDocuments(ctx context.Context, coll string, filter, opts bson.D) (int64, error) {
	pipeline := bson.A{bson.D{{Key: "$match", Value: filter}}}
	cmd := bson.D{{Key: "aggregate", Value: coll}}
	var extra bson.D
	for _, e := range opts {
		switch e.Key {
		case "skip":
			pipeline = append(pipeline, bson.D{{Key: "$skip", Value: e.Value}})
		case "limit":
			pipeline = append(pipeline, bson.D{{Key: "$limit", Value: e.Value}})
		case "hint", "collation", "maxTimeMS", "comment":
			extra = append(extra, e)
		default:
			return 0, fmt.Errorf("countDocuments 不支持选项 %s", e.Key)
		}
	}
	pipeline = append(pipeline, bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: 1}, {Key: "n", Value: bson.D{{Key: "$sum", Value: 1}}}}}})
	cmd = append(cmd, bson.E{Key: "pipeline", Value: pipeline}, bson.E{Key: "cursor", Value: bson.D{}})
	cmd = append(cmd, extra...)
	cur, err := o.s.c.db(o.db).RunCommandCursor(ctx, cmd, options.RunCmd().SetReadPreference(o.s.readPref()))
	if err != nil {
		return 0, err
	}
	defer cur.Close(ctx)
	if cur.Next(ctx) {
		n, _ := cur.Current.Lookup("n").AsInt64OK()
		return n, nil
	}
	return 0, cur.Err()
}

func (o *op) distinctCmd(coll string, args []any) (bson.D, error) {
	field, err := asString(firstOf(args, 0), "字段名")
	if err != nil {
		return nil, err
	}
	filter, err := asDoc(firstOf(args, 1), "过滤条件")
	if err != nil {
		return nil, err
	}
	cmd := bson.D{{Key: "distinct", Value: coll}, {Key: "key", Value: field}, {Key: "query", Value: filter}}
	if opt := firstOf(args, 2); opt != nil {
		od, err := asDoc(opt, "选项")
		if err != nil {
			return nil, err
		}
		cmd = append(cmd, od...)
	}
	return cmd, nil
}

// writeOpts 写命令的选项里允许带到命令上的字段。
var writeCmdFields = map[string]bool{"writeConcern": true, "bypassDocumentValidation": true, "comment": true, "let": true, "ordered": true}

func (o *op) insert(ctx context.Context, m string) (*driver.Result, error) {
	coll := o.st.Coll
	var docs bson.A
	switch m {
	case "insertOne":
		d, ok := o.arg(0).(bson.D)
		if !ok {
			return nil, errors.New("insertOne 的参数应该是一篇文档（对象）")
		}
		docs = bson.A{d}
	case "insertMany":
		a, err := asArray(o.arg(0), "insertMany 的参数")
		if err != nil {
			return nil, err
		}
		docs = a
	case "insert":
		switch x := o.arg(0).(type) {
		case bson.D:
			docs = bson.A{x}
		case bson.A:
			docs = x
		default:
			return nil, errors.New("insert 的参数应该是文档或文档数组")
		}
	}
	if len(docs) == 0 {
		return nil, errors.New("没有要插入的文档")
	}
	ids := make([]any, len(docs))
	for i, x := range docs {
		d, ok := x.(bson.D)
		if !ok {
			return nil, fmt.Errorf("第 %d 篇不是文档（对象）", i+1)
		}
		if id, ok := get(d, "_id"); ok {
			ids[i] = id
		} else {
			id := bson.NewObjectID()
			docs[i] = append(bson.D{{Key: "_id", Value: id}}, d...)
			ids[i] = id
		}
	}
	optsDoc, err := optDoc(o.arg(1), "选项")
	if err != nil {
		return nil, err
	}
	ordered := true
	var extra bson.D
	for _, e := range optsDoc {
		if !writeCmdFields[e.Key] {
			return nil, fmt.Errorf("%s 不支持选项 %s", m, e.Key)
		}
		if e.Key == "ordered" {
			ordered = truthy(e.Value)
			continue
		}
		extra = append(extra, e)
	}
	var n int64
	for startIdx := 0; startIdx < len(docs); startIdx += 1000 {
		end := startIdx + 1000
		if end > len(docs) {
			end = len(docs)
		}
		cmd := bson.D{{Key: "insert", Value: coll}, {Key: "documents", Value: docs[startIdx:end]}, {Key: "ordered", Value: ordered}}
		cmd = append(cmd, extra...)
		raw, err := o.runWrite(ctx, o.db, cmd)
		if err != nil {
			if n > 0 {
				return nil, fmt.Errorf("已插入 %d 篇，之后出错：%w", n, err)
			}
			return nil, err
		}
		c, _ := raw.Lookup("n").AsInt64OK()
		n += c
	}
	var reply bson.D
	if m == "insertOne" {
		reply = bson.D{{Key: "acknowledged", Value: true}, {Key: "insertedId", Value: ids[0]}}
	} else {
		idDoc := bson.D{}
		for i, id := range ids {
			idDoc = append(idDoc, bson.E{Key: strconv.Itoa(i), Value: id})
		}
		reply = bson.D{{Key: "acknowledged", Value: true}, {Key: "insertedIds", Value: idDoc}}
	}
	res, err := valueResult(reply)
	if err != nil {
		return nil, err
	}
	res.Affected = n
	return res, nil
}

// updateCmd updateOne / updateMany / update / replaceOne → update 命令。
func (o *op) updateCmd(coll, m string, args []any) (bson.D, error) {
	filter, err := asDoc(firstOf(args, 0), "过滤条件")
	if err != nil {
		return nil, err
	}
	upd := firstOf(args, 1)
	if upd == nil {
		return nil, fmt.Errorf("%s 需要更新内容", m)
	}
	optsDoc, err := optDoc(firstOf(args, 2), "选项")
	if err != nil {
		return nil, err
	}
	multi := m == "updateMany"
	switch u := upd.(type) {
	case bson.D:
		ops := hasOperators(u)
		switch m {
		case "updateOne", "updateMany":
			if !ops {
				return nil, fmt.Errorf("%s 的更新要用更新操作符（如 $set）；整篇替换请用 replaceOne", m)
			}
		case "replaceOne":
			if ops || len(u) > 0 && strings.HasPrefix(u[0].Key, "$") {
				return nil, errors.New("replaceOne 的替换文档不能有更新操作符")
			}
		}
	case bson.A:
		if m == "replaceOne" {
			return nil, errors.New("replaceOne 的替换内容应该是文档")
		}
	default:
		return nil, fmt.Errorf("%s 的更新内容应该是对象或聚合管道", m)
	}
	stmt := bson.D{{Key: "q", Value: filter}, {Key: "u", Value: upd}}
	var extra bson.D
	for _, e := range optsDoc {
		switch e.Key {
		case "upsert", "arrayFilters", "collation", "hint", "sort":
			stmt = append(stmt, e)
		case "multi":
			if m == "update" {
				multi = truthy(e.Value)
			}
		default:
			if !writeCmdFields[e.Key] {
				return nil, fmt.Errorf("%s 不支持选项 %s", m, e.Key)
			}
			extra = append(extra, e)
		}
	}
	if m == "update" && multi {
		if d, ok := upd.(bson.D); ok && !hasOperators(d) {
			return nil, errors.New("整篇替换不能与 multi: true 一起用")
		}
	}
	stmt = append(stmt, bson.E{Key: "multi", Value: multi})
	cmd := bson.D{{Key: "update", Value: coll}, {Key: "updates", Value: bson.A{stmt}}, {Key: "ordered", Value: true}}
	return append(cmd, extra...), nil
}

func updateReply(raw bson.Raw) *driver.Result {
	n, _ := raw.Lookup("n").AsInt64OK()
	mod, _ := raw.Lookup("nModified").AsInt64OK()
	var upsertedID any
	upserted := int64(0)
	if v, err := raw.LookupErr("upserted"); err == nil {
		vals, _ := bson.Raw(v.Value).Values()
		for _, x := range vals {
			if d, ok := x.DocumentOK(); ok {
				upserted++
				if id, err := d.LookupErr("_id"); err == nil {
					upsertedID = id
				}
			}
		}
	}
	reply := bson.D{{Key: "acknowledged", Value: true}, {Key: "insertedId", Value: upsertedID}, {Key: "matchedCount", Value: n - upserted},
		{Key: "modifiedCount", Value: mod}, {Key: "upsertedCount", Value: upserted}}
	res, err := valueResult(reply)
	if err != nil {
		return &driver.Result{Kind: driver.KindExec, Affected: n}
	}
	res.Affected = n
	return res
}

// deleteCmd deleteOne / deleteMany / remove → delete 命令。
func (o *op) deleteCmd(coll, m string, args []any) (bson.D, error) {
	filter, err := asDoc(firstOf(args, 0), "过滤条件")
	if err != nil {
		return nil, err
	}
	limit := 0
	if m == "deleteOne" {
		limit = 1
	}
	stmt := bson.D{{Key: "q", Value: filter}}
	var extra bson.D
	switch x := firstOf(args, 1).(type) {
	case nil:
	case bool:
		if m == "remove" && x {
			limit = 1
		}
	case bson.D:
		for _, e := range x {
			switch e.Key {
			case "justOne":
				if m == "remove" && truthy(e.Value) {
					limit = 1
				}
			case "collation", "hint":
				stmt = append(stmt, e)
			default:
				if !writeCmdFields[e.Key] {
					return nil, fmt.Errorf("%s 不支持选项 %s", m, e.Key)
				}
				extra = append(extra, e)
			}
		}
	default:
		return nil, fmt.Errorf("%s 的选项应该是对象", m)
	}
	stmt = append(stmt, bson.E{Key: "limit", Value: limit})
	cmd := bson.D{{Key: "delete", Value: coll}, {Key: "deletes", Value: bson.A{stmt}}, {Key: "ordered", Value: true}}
	return append(cmd, extra...), nil
}

// findAndModifyCmd findOneAndUpdate / findOneAndReplace / findOneAndDelete / findAndModify。
func (o *op) findAndModifyCmd(coll, m string, args []any) (bson.D, error) {
	cmd := bson.D{{Key: "findAndModify", Value: coll}}
	if m == "findAndModify" {
		spec, err := asDoc(firstOf(args, 0), "findAndModify 的参数")
		if err != nil {
			return nil, err
		}
		for _, e := range spec {
			switch e.Key {
			case "query", "sort", "remove", "update", "new", "fields", "upsert", "bypassDocumentValidation", "writeConcern", "maxTimeMS",
				"collation", "arrayFilters", "hint", "comment", "let":
				cmd = append(cmd, e)
			default:
				return nil, fmt.Errorf("findAndModify 不支持字段 %s", e.Key)
			}
		}
		return cmd, nil
	}
	filter, err := asDoc(firstOf(args, 0), "过滤条件")
	if err != nil {
		return nil, err
	}
	cmd = append(cmd, bson.E{Key: "query", Value: filter})
	optIdx := 2
	switch m {
	case "findOneAndDelete":
		cmd = append(cmd, bson.E{Key: "remove", Value: true})
		optIdx = 1
	case "findOneAndUpdate":
		u := firstOf(args, 1)
		if d, ok := u.(bson.D); ok && !hasOperators(d) {
			return nil, errors.New("findOneAndUpdate 的更新要用更新操作符（如 $set）；整篇替换请用 findOneAndReplace")
		}
		if u == nil {
			return nil, errors.New("findOneAndUpdate 需要更新内容")
		}
		cmd = append(cmd, bson.E{Key: "update", Value: u})
	case "findOneAndReplace":
		u, ok := firstOf(args, 1).(bson.D)
		if !ok || hasOperators(u) {
			return nil, errors.New("findOneAndReplace 的替换内容应该是不带更新操作符的文档")
		}
		cmd = append(cmd, bson.E{Key: "update", Value: u})
	}
	optsDoc, err := optDoc(firstOf(args, optIdx), "选项")
	if err != nil {
		return nil, err
	}
	for _, e := range optsDoc {
		switch e.Key {
		case "projection":
			cmd = append(cmd, bson.E{Key: "fields", Value: e.Value})
		case "returnDocument":
			if s, _ := e.Value.(string); s == "after" {
				cmd = set(cmd, "new", true)
			}
		case "returnNewDocument":
			cmd = set(cmd, "new", truthy(e.Value))
		case "sort", "upsert", "arrayFilters", "collation", "hint", "maxTimeMS", "comment", "let", "bypassDocumentValidation", "writeConcern":
			cmd = append(cmd, e)
		default:
			return nil, fmt.Errorf("%s 不支持选项 %s", m, e.Key)
		}
	}
	return cmd, nil
}

// bulkWrite 用驱动的批量写（保持顺序、自动分批）。
func (o *op) bulkWrite(ctx context.Context) (*driver.Result, error) {
	ops, err := asArray(o.arg(0), "bulkWrite 的参数")
	if err != nil {
		return nil, err
	}
	var models []mongo.WriteModel
	for i, x := range ops {
		d, ok := x.(bson.D)
		if !ok || len(d) != 1 {
			return nil, fmt.Errorf("第 %d 个操作写法不对，例如 {insertOne: {document: {…}}}", i+1)
		}
		body, ok := d[0].Value.(bson.D)
		if !ok {
			return nil, fmt.Errorf("第 %d 个操作写法不对", i+1)
		}
		filter, _ := get(body, "filter")
		if filter == nil {
			filter = bson.D{}
		}
		upsert := false
		if v, ok := get(body, "upsert"); ok {
			upsert = truthy(v)
		}
		switch d[0].Key {
		case "insertOne":
			doc, ok := get(body, "document")
			if !ok {
				return nil, fmt.Errorf("第 %d 个 insertOne 缺少 document", i+1)
			}
			models = append(models, mongo.NewInsertOneModel().SetDocument(doc))
		case "updateOne", "updateMany":
			u, ok := get(body, "update")
			if !ok {
				return nil, fmt.Errorf("第 %d 个 %s 缺少 update", i+1, d[0].Key)
			}
			if d[0].Key == "updateOne" {
				m := mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(u).SetUpsert(upsert)
				if af, ok := get(body, "arrayFilters"); ok {
					if a, ok := af.(bson.A); ok {
						m.SetArrayFilters([]any(a))
					}
				}
				models = append(models, m)
			} else {
				m := mongo.NewUpdateManyModel().SetFilter(filter).SetUpdate(u).SetUpsert(upsert)
				if af, ok := get(body, "arrayFilters"); ok {
					if a, ok := af.(bson.A); ok {
						m.SetArrayFilters([]any(a))
					}
				}
				models = append(models, m)
			}
		case "replaceOne":
			r, ok := get(body, "replacement")
			if !ok {
				return nil, fmt.Errorf("第 %d 个 replaceOne 缺少 replacement", i+1)
			}
			models = append(models, mongo.NewReplaceOneModel().SetFilter(filter).SetReplacement(r).SetUpsert(upsert))
		case "deleteOne":
			models = append(models, mongo.NewDeleteOneModel().SetFilter(filter))
		case "deleteMany":
			models = append(models, mongo.NewDeleteManyModel().SetFilter(filter))
		default:
			return nil, fmt.Errorf("第 %d 个操作 %s 不支持", i+1, d[0].Key)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("没有要执行的操作")
	}
	bo := options.BulkWrite()
	if od, ok := o.arg(1).(bson.D); ok {
		if v, ok := get(od, "ordered"); ok {
			bo.SetOrdered(truthy(v))
		}
	}
	r, err := o.s.c.db(o.db).Collection(o.st.Coll).BulkWrite(ctx, models, bo)
	if err != nil {
		return nil, err
	}
	reply := bson.D{{Key: "acknowledged", Value: true}, {Key: "insertedCount", Value: r.InsertedCount}, {Key: "matchedCount", Value: r.MatchedCount},
		{Key: "modifiedCount", Value: r.ModifiedCount}, {Key: "deletedCount", Value: r.DeletedCount}, {Key: "upsertedCount", Value: r.UpsertedCount}}
	res, err := valueResult(reply)
	if err != nil {
		return nil, err
	}
	res.Affected = r.InsertedCount + r.ModifiedCount + r.DeletedCount + r.UpsertedCount
	return res, nil
}

// indexName 与 mongosh 相同的默认索引名：字段_方向 用下划线连接。
func indexName(keys bson.D) string {
	parts := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		parts = append(parts, k.Key)
		switch v := k.Value.(type) {
		case string:
			parts = append(parts, v)
		case int32:
			parts = append(parts, strconv.FormatInt(int64(v), 10))
		case int64:
			parts = append(parts, strconv.FormatInt(v, 10))
		case float64:
			parts = append(parts, mshell.JSNumberString(v))
		default:
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, "_")
}

// createIndexesCmd createIndex(keys, options) / createIndexes([keys…], options)。
func createIndexesCmd(coll, m string, args []any) (bson.D, error) {
	var keysList []bson.D
	if m == "createIndexes" {
		a, err := asArray(firstOf(args, 0), "索引键列表")
		if err != nil {
			return nil, err
		}
		for _, x := range a {
			d, ok := x.(bson.D)
			if !ok || len(d) == 0 {
				return nil, errors.New("索引键应该是非空对象")
			}
			keysList = append(keysList, d)
		}
	} else {
		d, ok := firstOf(args, 0).(bson.D)
		if !ok || len(d) == 0 {
			return nil, errors.New("索引键应该是非空对象，例如 {age: 1}")
		}
		keysList = []bson.D{d}
	}
	optsDoc, err := optDoc(firstOf(args, 1), "索引选项")
	if err != nil {
		return nil, err
	}
	var specs bson.A
	var extra bson.D
	for _, keys := range keysList {
		spec := bson.D{{Key: "key", Value: keys}}
		named := false
		for _, e := range optsDoc {
			switch e.Key {
			case "commitQuorum", "comment":
				continue
			case "name":
				named = true
			}
			spec = append(spec, e)
		}
		if !named {
			spec = append(spec, bson.E{Key: "name", Value: indexName(keys)})
		}
		specs = append(specs, spec)
	}
	for _, e := range optsDoc {
		if e.Key == "commitQuorum" || e.Key == "comment" {
			extra = append(extra, e)
		}
	}
	cmd := bson.D{{Key: "createIndexes", Value: coll}, {Key: "indexes", Value: specs}}
	return append(cmd, extra...), nil
}

func timeoutOf(sec int) time.Duration { return time.Duration(sec) * time.Second }
