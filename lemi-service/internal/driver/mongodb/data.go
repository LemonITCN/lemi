package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// 表格浏览与编辑（docs/drivers/mongodb.md §7）。

// parseDocArg 表格页的过滤器 / 排序 / 投影：shell 字面量写法（兼容 JSON 与 Extended JSON），必须是对象。
func parseDocArg(text, what string) (bson.D, error) {
	v, err := mshell.ParseValue(text)
	if err != nil {
		return nil, fmt.Errorf("%s：%w", what, err)
	}
	if v == nil {
		return bson.D{}, nil
	}
	d, ok := v.(bson.D)
	if !ok {
		return nil, fmt.Errorf("%s应该是对象，例如 {\"age\": {\"$gt\": 18}}", what)
	}
	return d, nil
}

// BrowseData 实现 driver.DataBrowser：where 过滤器、order_by 排序、projection 投影，skip / limit 分页。
func (c *Conn) BrowseData(ctx context.Context, q driver.DataRequest) (*driver.DataPage, error) {
	if q.Table == "" {
		return nil, errors.New("请指定集合")
	}
	filter, err := parseDocArg(q.Where, "过滤条件")
	if err != nil {
		return nil, err
	}
	sortD, err := parseDocArg(q.OrderBy, "排序")
	if err != nil {
		return nil, err
	}
	proj, err := parseDocArg(q.Projection, "投影")
	if err != nil {
		return nil, err
	}
	off := q.Offset
	if q.Cursor != "" {
		if n, err := strconv.Atoi(q.Cursor); err == nil && n >= 0 {
			off = n
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 500
	}
	cmd := bson.D{{Key: "find", Value: q.Table}, {Key: "filter", Value: filter}}
	if len(sortD) > 0 {
		cmd = append(cmd, bson.E{Key: "sort", Value: sortD})
	}
	if len(proj) > 0 {
		cmd = append(cmd, bson.E{Key: "projection", Value: proj})
	}
	if off > 0 {
		cmd = append(cmd, bson.E{Key: "skip", Value: int64(off)})
	}
	cmd = append(cmd, bson.E{Key: "limit", Value: int64(limit + 1)}, bson.E{Key: "batchSize", Value: int64(limit + 1)})
	cur, err := c.db(q.Database).RunCommandCursor(ctx, cmd, options.RunCmd().SetReadPreference(c.readPref))
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	var docs []bson.Raw
	for cur.Next(ctx) {
		docs = append(docs, append(bson.Raw(nil), cur.Current...))
	}
	if err := cur.Err(); err != nil {
		return nil, c.clean(err)
	}
	more := len(docs) > limit
	if more {
		docs = docs[:limit]
	}
	cols := columnsOf(docs)
	res := &driver.Result{Kind: driver.KindRows, Model: driver.ModelDocument, Columns: resultColumns(cols, docs, q.Database, q.Table), HasMore: more}
	res.Rows = make([][]any, 0, len(docs))
	for _, d := range docs {
		res.Rows = append(res.Rows, rowOf(d, cols, q.CellLimit))
	}
	if more {
		res.Cursor = strconv.Itoa(off + limit)
	}
	res.Editable = c.editableColl(ctx, q.Database, q.Table, proj)
	return &driver.DataPage{Result: res}, nil
}

// editableColl 表格能否编辑（键 _id）：普通集合、连接不是只读、投影没有排除 _id 或计算字段。
func (c *Conn) editableColl(ctx context.Context, db, coll string, proj bson.D) *driver.Editable {
	no := func(why string) *driver.Editable { return &driver.Editable{OK: false, Reason: why} }
	if c.cfg.ReadOnly {
		return no("该连接设为只读")
	}
	if strings.HasPrefix(coll, "system.") {
		return no("系统集合不能直接修改")
	}
	for _, e := range proj {
		switch v := e.Value.(type) {
		case int32, int64, float64, bool:
			if e.Key == "_id" && !truthy(v) {
				return no("投影里排除了 _id")
			}
		default:
			return no("投影里有计算出来的字段")
		}
	}
	list, err := c.listColls(ctx, db, bson.D{{Key: "name", Value: coll}})
	if err == nil && len(list) == 1 && list[0].typ == "view" {
		return no("视图不能直接修改")
	}
	return &driver.Editable{OK: true, Database: db, Table: coll, Key: []string{"_id"}}
}

// CountData 实现 driver.DataBrowser：countDocuments。
func (c *Conn) CountData(ctx context.Context, q driver.DataRequest) (int64, error) {
	filter, err := parseDocArg(q.Where, "过滤条件")
	if err != nil {
		return 0, err
	}
	n, err := c.db(q.Database).Collection(q.Table).CountDocuments(ctx, filter)
	return n, c.clean(err)
}

// ---------------- 编辑 ----------------

// shellJSON 命令文本里的值（Lemi 文档 JSON，可以原样粘回控制台执行）。
func shellJSON(v any) string {
	rv, err := toRawValue(v)
	if err != nil {
		return "null"
	}
	return string(rawJSON(rv, modeExact))
}

func collRef(coll string) string {
	if coll != "" && !strings.ContainsAny(coll, ".- ") && isIdent(coll) {
		return "db." + coll
	}
	b, _ := json.Marshal(coll)
	return "db.getCollection(" + string(b) + ")"
}

func isIdent(s string) bool {
	for i, r := range s {
		if r == '_' || r == '$' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r >= 0x80 || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return s != ""
}

// errConflict 乐观并发冲突。
func errConflict(i int) error {
	return fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1)
}

// planned 是一处修改：命令文本与执行函数。
type planned struct {
	text string
	run  func(ctx context.Context) error
}

// ApplyData 实现 driver.DataEditor：副本集与分片集群上整批在一个事务里执行；单机逐条执行并报告已执行的部分。
func (c *Conn) ApplyData(ctx context.Context, req driver.DataApply) (*driver.DataApplyResult, error) {
	if c.cfg.ReadOnly && !req.DryRun {
		return nil, driver.ErrReadOnly
	}
	if req.Table == "" {
		return nil, errors.New("请指定集合")
	}
	if err := mshell.ValidCollName(req.Table); err != nil {
		return nil, err
	}
	_, txOK := c.topology(ctx)
	res := &driver.DataApplyResult{FailedAt: -1, Statements: []string{}, Atomic: txOK}
	coll := c.db(req.Database).Collection(req.Table)
	var steps []planned
	for i, ch := range req.Changes {
		p, key, err := c.planChange(coll, req.Table, i, ch)
		if err != nil {
			res.Statements = append(res.Statements, fmt.Sprintf("// 第 %d 处修改：%s", i+1, err.Error()))
			res.FailedAt, res.Error = i, err.Error()
			return res, nil
		}
		res.Statements = append(res.Statements, p.text)
		if key != nil {
			res.InsertedKeys = append(res.InsertedKeys, key)
		}
		steps = append(steps, p)
	}
	if req.DryRun {
		res.InsertedKeys = nil
		return res, nil
	}
	if txOK {
		applied, failedAt, err := c.runInTx(ctx, steps)
		if err == nil {
			res.Applied = applied
			return res, nil
		}
		if failedAt >= 0 {
			res.Applied, res.FailedAt, res.Error = 0, failedAt, c.clean(err).Error()
			return res, nil
		}
		// 服务器不接受事务（例如单节点直连的从节点、云服务限制）：改为逐条执行
		res.Atomic = false
	}
	for i, p := range steps {
		if err := p.run(ctx); err != nil {
			res.Applied, res.FailedAt, res.Error = i, i, c.clean(err).Error()
			return res, nil
		}
	}
	res.Applied = len(steps)
	return res, nil
}

// runInTx 在一个事务里执行全部步骤。failedAt >= 0 表示某一步失败（已回滚）；failedAt = -1 且 err 不为空表示事务本身用不了。
func (c *Conn) runInTx(ctx context.Context, steps []planned) (int, int, error) {
	sess, err := c.client.StartSession()
	if err != nil {
		return 0, -1, err
	}
	defer sess.EndSession(context.Background())
	if err := sess.StartTransaction(options.Transaction().SetReadPreference(readpref.Primary())); err != nil {
		return 0, -1, err
	}
	sctx := mongo.NewSessionContext(ctx, sess)
	for i, p := range steps {
		if err := p.run(sctx); err != nil {
			_ = sess.AbortTransaction(context.Background())
			if i == 0 && txUnsupported(err) {
				return 0, -1, err
			}
			return 0, i, err
		}
	}
	if err := sess.CommitTransaction(ctx); err != nil {
		_ = sess.AbortTransaction(context.Background())
		return 0, len(steps) - 1, err
	}
	return len(steps), -1, nil
}

// txUnsupported 服务器不支持事务的错误（单机、不支持的部署）。
func txUnsupported(err error) bool {
	var ce mongo.CommandError
	if errors.As(err, &ce) && (ce.Code == 20 || ce.Code == 263) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "Transaction numbers are only allowed") || strings.Contains(msg, "transactions are not supported")
}

// decodeKey 取变更里的 _id。
func decodeKey(key map[string]any) (any, error) {
	raw, ok := key["_id"]
	if !ok {
		return nil, errors.New("缺少 _id")
	}
	v, unset, err := wireToBSON(raw)
	if err != nil {
		if errors.Is(err, errTruncated) {
			return nil, errors.New("_id 太长被截断了，不能定位这篇文档")
		}
		return nil, err
	}
	if unset {
		return nil, errors.New("文档没有 _id，不能修改")
	}
	return v, nil
}

// planChange 生成一处修改的命令文本与执行函数。insert 另返回新文档的键（单元格编码）。
func (c *Conn) planChange(coll *mongo.Collection, name string, i int, ch driver.DataChange) (planned, any, error) {
	ref := collRef(name)
	switch ch.Op {
	case "insert":
		var doc bson.D
		if text, ok := ch.Args["doc"].(string); ok && strings.TrimSpace(text) != "" {
			d, err := extDoc(text)
			if err != nil {
				return planned{}, nil, err
			}
			doc = d
		} else {
			keys := make([]string, 0, len(ch.Values))
			for k := range ch.Values {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if _, ok := ch.Values["_id"]; ok {
				keys = append([]string{"_id"}, without2(keys, "_id")...)
			}
			for _, k := range keys {
				v, unset, err := wireToBSON(ch.Values[k])
				if err != nil {
					return planned{}, nil, fmt.Errorf("字段 %s：%w", k, err)
				}
				if !unset {
					doc = append(doc, bson.E{Key: k, Value: v})
				}
			}
		}
		if why := mshell.ForbiddenIn(doc); why != "" {
			return planned{}, nil, errors.New("不允许：" + why)
		}
		id, ok := get(doc, "_id")
		if !ok {
			id = bson.NewObjectID()
			doc = append(bson.D{{Key: "_id", Value: id}}, doc...)
		}
		rv, _ := toRawValue(id)
		text := ref + ".insertOne(" + shellJSON(doc) + ")"
		return planned{text: text, run: func(ctx context.Context) error {
			_, err := coll.InsertOne(ctx, doc)
			return err
		}}, encodeCell(rv, 0), nil
	case "update":
		id, err := decodeKey(ch.Key)
		if err != nil {
			return planned{}, nil, err
		}
		type fieldVal struct {
			name  string
			val   any
			unset bool
			skip  bool // 截断的旧值不比较
		}
		var sets, olds []fieldVal
		names := make([]string, 0, len(ch.Set))
		for k := range ch.Set {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if k == "_id" {
				return planned{}, nil, errors.New("不能修改 _id")
			}
			v, unset, err := wireToBSON(ch.Set[k])
			if err != nil {
				return planned{}, nil, fmt.Errorf("字段 %s：%w", k, err)
			}
			sets = append(sets, fieldVal{name: k, val: v, unset: unset})
		}
		if len(sets) == 0 {
			return planned{}, nil, errors.New("没有要修改的字段")
		}
		oldNames := make([]string, 0, len(ch.Old))
		for k := range ch.Old {
			oldNames = append(oldNames, k)
		}
		sort.Strings(oldNames)
		for _, k := range oldNames {
			v, unset, err := wireToBSON(ch.Old[k])
			if err != nil {
				if errors.Is(err, errTruncated) {
					olds = append(olds, fieldVal{name: k, skip: true})
					continue
				}
				return planned{}, nil, fmt.Errorf("字段 %s 的旧值：%w", k, err)
			}
			olds = append(olds, fieldVal{name: k, val: v, unset: unset})
		}
		// 预览文本（按前端传来的值，字段顺序在执行时再按库里的原值对齐）
		setD, unsetD := bson.D{}, bson.D{}
		for _, f := range sets {
			if f.unset {
				unsetD = append(unsetD, bson.E{Key: f.name, Value: ""})
			} else {
				setD = append(setD, bson.E{Key: f.name, Value: f.val})
			}
		}
		upd := bson.D{}
		if len(setD) > 0 {
			upd = append(upd, bson.E{Key: "$set", Value: setD})
		}
		if len(unsetD) > 0 {
			upd = append(upd, bson.E{Key: "$unset", Value: unsetD})
		}
		filterText := bson.D{{Key: "_id", Value: id}}
		for _, f := range olds {
			if f.skip {
				continue
			}
			switch {
			case f.unset:
				filterText = append(filterText, bson.E{Key: f.name, Value: bson.D{{Key: "$exists", Value: false}}})
			case f.val == nil:
				filterText = append(filterText, bson.E{Key: f.name, Value: bson.D{{Key: "$type", Value: "null"}}})
			default:
				filterText = append(filterText, bson.E{Key: f.name, Value: bson.D{{Key: "$eq", Value: f.val}}})
			}
		}
		if why := mshell.ForbiddenIn(upd); why != "" {
			return planned{}, nil, errors.New("不允许：" + why)
		}
		text := ref + ".updateOne(" + shellJSON(filterText) + ", " + shellJSON(upd) + ")"
		return planned{text: text, run: func(ctx context.Context) error {
			cur, err := findExact(ctx, coll, id)
			if err != nil {
				return err
			}
			if cur == nil {
				return errConflict(i)
			}
			exactID := cur.Lookup("_id")
			filter := bson.D{{Key: "_id", Value: exactID}}
			var exprs bson.A
			for _, f := range olds {
				if f.skip {
					continue
				}
				special := strings.Contains(f.name, ".") || strings.HasPrefix(f.name, "$")
				var stored bson.RawValue
				if v, err := cur.LookupErr(f.name); err == nil && !special {
					stored = v
				} else if special {
					stored = lookupTop(cur, f.name)
				}
				switch {
				case f.unset && special:
					exprs = append(exprs, bson.D{{Key: "$eq", Value: bson.A{bson.D{{Key: "$type", Value: getField(f.name)}}, "missing"}}})
				case f.unset:
					filter = append(filter, bson.E{Key: f.name, Value: bson.D{{Key: "$exists", Value: false}}})
				case f.val == nil && special:
					exprs = append(exprs, bson.D{{Key: "$eq", Value: bson.A{bson.D{{Key: "$type", Value: getField(f.name)}}, "null"}}})
				case f.val == nil:
					filter = append(filter, bson.E{Key: f.name, Value: bson.D{{Key: "$type", Value: "null"}}})
				default:
					v := reorderLike(f.val, stored)
					_, isUndef := v.(bson.Undefined)
					switch {
					case isUndef && !special:
						// 服务器不能拿 undefined 做比较：按类型匹配
						filter = append(filter, bson.E{Key: f.name, Value: bson.D{{Key: "$type", Value: "undefined"}}})
					case special || hasUndefined(v):
						exprs = append(exprs, bson.D{{Key: "$eq", Value: bson.A{getField(f.name), bson.D{{Key: "$literal", Value: v}}}}})
					default:
						// 显式 $eq：值是正则时按「同一个正则」比较，而不是拿它去匹配字符串
						filter = append(filter, bson.E{Key: f.name, Value: bson.D{{Key: "$eq", Value: v}}})
					}
				}
			}
			if len(exprs) == 1 {
				filter = append(filter, bson.E{Key: "$expr", Value: exprs[0]})
			} else if len(exprs) > 1 {
				filter = append(filter, bson.E{Key: "$expr", Value: bson.D{{Key: "$and", Value: exprs}}})
			}
			var update any
			special := false
			for _, f := range sets {
				if strings.Contains(f.name, ".") || strings.HasPrefix(f.name, "$") {
					special = true
				}
			}
			if special {
				// 字段名带点或以 $ 开头：用聚合管道更新（$setField / $unsetField，MongoDB 5.0+）
				var root any = "$$ROOT"
				for _, f := range sets {
					if f.unset {
						root = bson.D{{Key: "$unsetField", Value: bson.D{{Key: "field", Value: f.name}, {Key: "input", Value: root}}}}
					} else {
						v := reorderLike(f.val, lookupTop(cur, f.name))
						root = bson.D{{Key: "$setField", Value: bson.D{{Key: "field", Value: f.name}, {Key: "input", Value: root},
							{Key: "value", Value: bson.D{{Key: "$literal", Value: v}}}}}}
					}
				}
				update = bson.A{bson.D{{Key: "$replaceWith", Value: root}}}
			} else {
				setD, unsetD := bson.D{}, bson.D{}
				for _, f := range sets {
					if f.unset {
						unsetD = append(unsetD, bson.E{Key: f.name, Value: ""})
					} else {
						stored, _ := cur.LookupErr(f.name)
						setD = append(setD, bson.E{Key: f.name, Value: reorderLike(f.val, stored)})
					}
				}
				u := bson.D{}
				if len(setD) > 0 {
					u = append(u, bson.E{Key: "$set", Value: setD})
				}
				if len(unsetD) > 0 {
					u = append(u, bson.E{Key: "$unset", Value: unsetD})
				}
				update = u
			}
			r, err := coll.UpdateOne(ctx, filter, update)
			if err != nil {
				return err
			}
			if r.MatchedCount != 1 {
				return errConflict(i)
			}
			return nil
		}}, nil, nil
	case "delete":
		id, err := decodeKey(ch.Key)
		if err != nil {
			return planned{}, nil, err
		}
		text := ref + ".deleteOne(" + shellJSON(bson.D{{Key: "_id", Value: id}}) + ")"
		return planned{text: text, run: func(ctx context.Context) error {
			cur, err := findExact(ctx, coll, id)
			if err != nil {
				return err
			}
			if cur == nil {
				return errConflict(i)
			}
			r, err := coll.DeleteOne(ctx, bson.D{{Key: "_id", Value: cur.Lookup("_id")}})
			if err != nil {
				return err
			}
			if r.DeletedCount != 1 {
				return errConflict(i)
			}
			return nil
		}}, nil, nil
	case "replace":
		text, _ := ch.Args["doc"].(string)
		oldText, _ := ch.Args["old"].(string)
		if strings.TrimSpace(text) == "" {
			return planned{}, nil, errors.New("缺少新文档")
		}
		doc, err := extDoc(text)
		if err != nil {
			return planned{}, nil, err
		}
		if why := mshell.ForbiddenIn(doc); why != "" {
			return planned{}, nil, errors.New("不允许：" + why)
		}
		var oldDoc bson.D
		if strings.TrimSpace(oldText) != "" {
			if oldDoc, err = extDoc(oldText); err != nil {
				return planned{}, nil, fmt.Errorf("旧文档：%w", err)
			}
		}
		var id any
		if ch.Key != nil {
			if id, err = decodeKey(ch.Key); err != nil {
				return planned{}, nil, err
			}
		} else if v, ok := get(oldDoc, "_id"); ok {
			id = v
		} else if v, ok := get(doc, "_id"); ok {
			id = v
		} else {
			return planned{}, nil, errors.New("缺少 _id")
		}
		if nid, ok := get(doc, "_id"); ok {
			a, _ := toRawValue(nid)
			b, _ := toRawValue(id)
			if !a.Equal(b) {
				return planned{}, nil, errors.New("不能修改 _id（要换 _id 请新增一篇再删除旧的）")
			}
		} else {
			doc = append(bson.D{{Key: "_id", Value: id}}, doc...)
		}
		filterText := bson.D{{Key: "_id", Value: id}}
		if oldDoc != nil {
			filterText = append(filterText, bson.E{Key: "$expr", Value: bson.D{{Key: "$eq", Value: bson.A{"$$ROOT", bson.D{{Key: "$literal", Value: oldDoc}}}}}})
		}
		text2 := ref + ".replaceOne(" + shellJSON(filterText) + ", " + shellJSON(doc) + ")"
		return planned{text: text2, run: func(ctx context.Context) error {
			cur, err := findExact(ctx, coll, id)
			if err != nil {
				return err
			}
			if cur == nil {
				return errConflict(i)
			}
			filter := bson.D{{Key: "_id", Value: cur.Lookup("_id")}}
			if oldDoc != nil {
				full := append(filter, bson.E{Key: "$expr", Value: bson.D{{Key: "$eq", Value: bson.A{"$$ROOT", bson.D{{Key: "$literal", Value: oldDoc}}}}}})
				r, err := coll.ReplaceOne(ctx, full, doc)
				if err == nil {
					if r.MatchedCount != 1 {
						return errConflict(i)
					}
					return nil
				}
				var ce mongo.CommandError
				if !errors.As(err, &ce) || !(ce.Code == 168 || ce.Code == 2 || ce.Code == 303 || ce.Code == 115) {
					return err
				}
				// 服务器不支持 $expr 整篇比较（DocumentDB、Cosmos 等）：逐个顶层字段比较
				for _, e := range oldDoc {
					if e.Key == "_id" || strings.Contains(e.Key, ".") || strings.HasPrefix(e.Key, "$") {
						continue
					}
					filter = append(filter, bson.E{Key: e.Key, Value: e.Value})
				}
			}
			r, err := coll.ReplaceOne(ctx, filter, doc)
			if err != nil {
				return err
			}
			if r.MatchedCount != 1 {
				return errConflict(i)
			}
			return nil
		}}, nil, nil
	}
	return planned{}, nil, fmt.Errorf("不支持的修改类型 %q", ch.Op)
}

func without2(list []string, x string) []string {
	out := list[:0:0]
	for _, s := range list {
		if s != x {
			out = append(out, s)
		}
	}
	return out
}

// hasUndefined 值里（含嵌套）有没有 undefined（服务器的查询不能拿它比较）。
func hasUndefined(v any) bool {
	switch x := v.(type) {
	case bson.Undefined:
		return true
	case bson.D:
		for _, e := range x {
			if hasUndefined(e.Value) {
				return true
			}
		}
	case bson.A:
		for _, e := range x {
			if hasUndefined(e) {
				return true
			}
		}
	}
	return false
}

func getField(name string) bson.D {
	return bson.D{{Key: "$getField", Value: bson.D{{Key: "field", Value: name}, {Key: "input", Value: "$$ROOT"}}}}
}

// lookupTop 取顶层字段（字段名可以带点）。
func lookupTop(d bson.Raw, name string) bson.RawValue {
	elems, _ := d.Elements()
	for _, e := range elems {
		if e.Key() == name {
			return e.Value()
		}
	}
	return bson.RawValue{}
}

// findExact 按 _id 找到文档（库里的原样 _id）。_id 是子文档时字段顺序可能在前端丢失：先按各子字段找，再比较内容。
func findExact(ctx context.Context, coll *mongo.Collection, id any) (bson.Raw, error) {
	d, isDoc := id.(bson.D)
	if !isDoc || len(d) <= 1 {
		raw, err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Raw()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return raw, err
	}
	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$type", Value: "object"}}}}
	for _, e := range d {
		if strings.Contains(e.Key, ".") || strings.HasPrefix(e.Key, "$") {
			continue
		}
		filter = append(filter, bson.E{Key: "_id." + e.Key, Value: e.Value})
	}
	cur, err := coll.Find(ctx, filter, options.Find().SetLimit(20))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	want, err := toRawValue(id)
	if err != nil {
		return nil, err
	}
	for cur.Next(ctx) {
		got := cur.Current.Lookup("_id")
		if sameUnordered(got, want) {
			return append(bson.Raw(nil), cur.Current...), nil
		}
	}
	return nil, cur.Err()
}

// sameUnordered 两个值是否相同（子文档不计字段顺序）。
func sameUnordered(a, b bson.RawValue) bool {
	if a.Type == bson.TypeEmbeddedDocument && b.Type == bson.TypeEmbeddedDocument {
		ae, _ := bson.Raw(a.Value).Elements()
		be, _ := bson.Raw(b.Value).Elements()
		if len(ae) != len(be) {
			return false
		}
		m := map[string]bson.RawValue{}
		for _, e := range be {
			m[e.Key()] = e.Value()
		}
		for _, e := range ae {
			v, ok := m[e.Key()]
			if !ok || !sameUnordered(e.Value(), v) {
				return false
			}
		}
		return true
	}
	if a.Type == bson.TypeArray && b.Type == bson.TypeArray {
		av, _ := bson.Raw(a.Value).Values()
		bv, _ := bson.Raw(b.Value).Values()
		if len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !sameUnordered(av[i], bv[i]) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}

// reorderLike 把子文档的字段按库里原值的顺序排（新字段排在后面）；数组按下标对齐。原值不是同类结构时原样返回。
func reorderLike(v any, stored bson.RawValue) any {
	switch x := v.(type) {
	case bson.D:
		if stored.Type != bson.TypeEmbeddedDocument {
			return x
		}
		elems, _ := bson.Raw(stored.Value).Elements()
		pos := map[string]int{}
		for i, e := range elems {
			pos[e.Key()] = i
		}
		out := make(bson.D, len(x))
		copy(out, x)
		sort.SliceStable(out, func(i, j int) bool {
			pi, oki := pos[out[i].Key]
			pj, okj := pos[out[j].Key]
			switch {
			case oki && okj:
				return pi < pj
			case oki:
				return true
			case okj:
				return false
			}
			return out[i].Key < out[j].Key
		})
		for i := range out {
			if sv, err := bson.Raw(stored.Value).LookupErr(out[i].Key); err == nil {
				out[i].Value = reorderLike(out[i].Value, sv)
			}
		}
		return out
	case bson.A:
		if stored.Type != bson.TypeArray {
			return x
		}
		vals, _ := bson.Raw(stored.Value).Values()
		out := make(bson.A, len(x))
		for i := range x {
			if i < len(vals) {
				out[i] = reorderLike(x[i], vals[i])
			} else {
				out[i] = x[i]
			}
		}
		return out
	}
	return v
}

// ReadCell 实现 driver.CellReader：取被截断的单元格的完整值；column 为空时返回整篇文档（$json，Lemi 文档 JSON）。
func (c *Conn) ReadCell(ctx context.Context, req driver.CellRequest) (any, driver.Column, error) {
	col := driver.Column{Name: req.Column, Origin: req.Column, Table: req.Table, Database: req.Database, Kind: "other"}
	id, err := decodeKey(req.Key)
	if err != nil {
		return nil, col, err
	}
	coll := c.db(req.Database).Collection(req.Table)
	doc, err := findExact(ctx, coll, id)
	if err != nil {
		return nil, col, c.clean(err)
	}
	if doc == nil {
		return nil, col, driver.ErrNotFound
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 16 << 20
	}
	if req.Column == "" {
		col.Name, col.Kind, col.Type = "$document", "json", "object"
		b := docJSON(doc, modeExact)
		if len(b) > limit {
			return nil, col, errors.New("文档太大，超过 16 MB")
		}
		return driver.JSONValue{V: json.RawMessage(b)}, col, nil
	}
	v := lookupTop(doc, req.Column)
	if v.Type == 0 {
		return driver.None, col, nil
	}
	col.Type = typeName(v.Type)
	col.Kind = kindOf(col.Type)
	return encodeCell(v, limit), col, nil
}

var (
	_ driver.DataBrowser = (*Conn)(nil)
	_ driver.DataEditor  = (*Conn)(nil)
	_ driver.CellReader  = (*Conn)(nil)
)
