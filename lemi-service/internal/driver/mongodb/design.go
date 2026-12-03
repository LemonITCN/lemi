package mongodb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// 设计器与对象管理动作（docs/drivers/mongodb.md §8）：索引、校验规则、集合选项；新建、删除、清空、改名。全部先预览后执行。

// designSpec 是设计器的 spec。
type designSpec struct {
	Name             string           `json:"name"`
	Indexes          *[]designIndex   `json:"indexes"`
	Validator        json.RawMessage  `json:"validator"`
	ValidationLevel  string           `json:"validation_level"`
	ValidationAction string           `json:"validation_action"`
	Options          *json.RawMessage `json:"options"`
}

type designIndex struct {
	Name    string          `json:"name"`
	Keys    json.RawMessage `json:"keys"`
	Unique  bool            `json:"unique"`
	Sparse  bool            `json:"sparse"`
	TTL     *int64          `json:"ttl"`
	Partial json.RawMessage `json:"partial"`
	Hidden  bool            `json:"hidden"`
	Options json.RawMessage `json:"options"`
}

// 建集合时才能定的选项。
var createOnly = map[string]bool{"capped": true, "timeseries": true, "collation": true, "clusteredIndex": true, "storageEngine": true,
	"indexOptionDefaults": true, "viewOn": true, "pipeline": true, "encryptedFields": true, "autoIndexId": true}

// collMod 能改的选项。
var modifiable = map[string]bool{"expireAfterSeconds": true, "changeStreamPreAndPostImages": true, "size": true, "max": true, "comment": true}

func nsRef(db, coll string) string {
	b, _ := json.Marshal(db)
	return "db.getSiblingDB(" + string(b) + ")." + strings.TrimPrefix(collRef(coll), "db.")
}

func dbRef(db string) string {
	b, _ := json.Marshal(db)
	return "db.getSiblingDB(" + string(b) + ")"
}

// jsonDoc 设计器里的 JSON（Extended JSON relaxed）→ 有序文档；空或 null 返回 nil。
func jsonDoc(raw json.RawMessage, what string) (bson.D, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil, nil
	}
	d, err := extDoc(string(t))
	if err != nil {
		return nil, fmt.Errorf("%s：%w", what, err)
	}
	if why := mshell.ForbiddenIn(d); why != "" {
		return nil, errors.New("不允许：" + why)
	}
	return d, nil
}

// indexSpec 期望的索引 → createIndexes 的一项。
func (ix designIndex) spec() (bson.D, error) {
	keys, err := jsonDoc(ix.Keys, "索引键")
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("索引需要键，例如 {\"age\": 1}")
	}
	name := strings.TrimSpace(ix.Name)
	if name == "" {
		name = indexName(keys)
	}
	d := bson.D{{Key: "key", Value: keys}, {Key: "name", Value: name}}
	if ix.Unique {
		d = append(d, bson.E{Key: "unique", Value: true})
	}
	if ix.Sparse {
		d = append(d, bson.E{Key: "sparse", Value: true})
	}
	if ix.TTL != nil {
		var ttl any = *ix.TTL
		if *ix.TTL >= 0 && *ix.TTL <= 2147483647 {
			ttl = int32(*ix.TTL)
		}
		d = append(d, bson.E{Key: "expireAfterSeconds", Value: ttl})
	}
	if p, err := jsonDoc(ix.Partial, "部分索引条件"); err != nil {
		return nil, err
	} else if len(p) > 0 {
		d = append(d, bson.E{Key: "partialFilterExpression", Value: p})
	}
	if ix.Hidden {
		d = append(d, bson.E{Key: "hidden", Value: true})
	}
	opts, err := jsonDoc(ix.Options, "索引选项")
	if err != nil {
		return nil, err
	}
	for _, e := range opts {
		switch e.Key {
		case "key", "name", "unique", "sparse", "expireAfterSeconds", "partialFilterExpression", "hidden", "v", "ns":
			continue
		}
		d = append(d, e)
	}
	return d, nil
}

// 服务器自己加的索引字段：期望的定义里没写时不算变化。
var serverIndexFields = map[string]bool{"v": true, "ns": true, "background": true, "textIndexVersion": true, "2dsphereIndexVersion": true,
	"collation": true, "weights": true, "default_language": true, "language_override": true}

// 布尔型的索引选项：false 与不写相同。
var boolIndexFields = map[string]bool{"unique": true, "sparse": true, "hidden": true}

// sameIndex 现有索引与期望的定义是否相同：键（有序）相同；期望里写了的选项与现有的一致（子文档只比较写了的字段，
// 服务器会补全 collation 等）；现有的选项期望里没写的，只允许是服务器自己加的或为 false 的布尔选项。
func sameIndex(existing, desired bson.D) bool {
	ek, _ := get(existing, "key")
	dk, _ := get(desired, "key")
	if canonValue(ek) != canonValue(dk) {
		return false
	}
	for _, e := range desired {
		if e.Key == "key" || e.Key == "name" {
			continue
		}
		old, has := get(existing, e.Key)
		if boolIndexFields[e.Key] {
			if truthy(old) != truthy(e.Value) {
				return false
			}
			continue
		}
		if !has || !subsetEqual(e.Value, old) {
			return false
		}
	}
	for _, e := range existing {
		if e.Key == "key" || e.Key == "name" || serverIndexFields[e.Key] {
			continue
		}
		if _, has := get(desired, e.Key); has {
			continue
		}
		if boolIndexFields[e.Key] && !truthy(e.Value) {
			continue
		}
		return false
	}
	return true
}

// subsetEqual 期望的值是否与现有的一致：子文档只比较期望里写了的字段，数组逐个比较，数字不分类型。
func subsetEqual(want, have any) bool {
	switch w := want.(type) {
	case bson.D:
		h, ok := asD(have)
		if !ok {
			return false
		}
		for _, e := range w {
			v, has := get(h, e.Key)
			if !has || !subsetEqual(e.Value, v) {
				return false
			}
		}
		return true
	case bson.A:
		h, ok := have.(bson.A)
		if !ok || len(h) != len(w) {
			return false
		}
		for i := range w {
			if !subsetEqual(w[i], h[i]) {
				return false
			}
		}
		return true
	}
	return canonValue(want) == canonValue(have)
}

func asD(v any) (bson.D, bool) {
	switch x := v.(type) {
	case bson.D:
		return x, true
	case bson.Raw:
		var d bson.D
		return d, bson.Unmarshal(x, &d) == nil
	}
	return nil, false
}

// normNums 把数字统一成 double，避免 1 与 1.0、int32 与 int64 被当成不同的索引定义。
func normNums(v any) any {
	switch x := v.(type) {
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case bson.D:
		out := make(bson.D, len(x))
		for i, e := range x {
			out[i] = bson.E{Key: e.Key, Value: normNums(e.Value)}
		}
		return out
	case bson.A:
		out := make(bson.A, len(x))
		for i, e := range x {
			out[i] = normNums(e)
		}
		return out
	case bson.Raw:
		var d bson.D
		if bson.Unmarshal(x, &d) == nil {
			return normNums(d)
		}
	case bson.RawValue:
		var out any
		if x.Type == bson.TypeEmbeddedDocument {
			var d bson.D
			if bson.Unmarshal(x.Value, &d) == nil {
				return normNums(d)
			}
		}
		if x.Unmarshal(&out) == nil {
			return normNums(out)
		}
	}
	return v
}

// existingIndexes 现有索引（名称 → 原始定义）。
func (c *Conn) existingIndexes(ctx context.Context, db, coll string) (map[string]bson.D, error) {
	cur, err := c.db(db).Collection(coll).Indexes().List(ctx)
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	out := map[string]bson.D{}
	for cur.Next(ctx) {
		var d bson.D
		if err := bson.Unmarshal(cur.Current, &d); err != nil {
			return nil, err
		}
		name, _ := cur.Current.Lookup("name").StringValueOK()
		out[name] = d
	}
	return out, c.clean(cur.Err())
}

func (c *Conn) guardWrite() error {
	if c.cfg.ReadOnly {
		return driver.ErrReadOnly
	}
	return nil
}

// cmdStep 执行一个命令的步骤。
func (c *Conn) cmdStep(text, db string, cmd bson.D) driver.PlanStep {
	return driver.PlanStep{Text: text, Run: func(ctx context.Context) error {
		if err := c.guardWrite(); err != nil {
			return err
		}
		_, err := c.runPrimary(ctx, db, cmd)
		return err
	}}
}

// PlanDesign 实现 driver.Designer。
func (c *Conn) PlanDesign(ctx context.Context, req driver.DesignRequest) (*driver.Plan, error) {
	var spec designSpec
	if len(bytes.TrimSpace(req.Spec)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(req.Spec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			return nil, fmt.Errorf("设计不正确：%w", err)
		}
	}
	db := req.Database
	if err := mshell.ValidDBName(db); err != nil {
		return nil, err
	}
	plan := &driver.Plan{Atomic: false}
	name := req.Table
	creating := name == ""
	if creating {
		name = strings.TrimSpace(spec.Name)
		if name == "" {
			return nil, errors.New("请填写集合名")
		}
	}
	if err := mshell.ValidCollName(name); err != nil {
		return nil, err
	}
	var current *collEntry
	if !creating {
		list, err := c.listColls(ctx, db, bson.D{{Key: "name", Value: name}})
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, driver.ErrNotFound
		}
		current = &list[0]
		if current.typ == "view" {
			return nil, errors.New("视图没有索引与校验规则，请修改视图的定义（删除后用 db.createView 重建）")
		}
	} else if list, err := c.listColls(ctx, db, bson.D{{Key: "name", Value: name}}); err == nil && len(list) > 0 {
		return nil, fmt.Errorf("集合 %s 已经存在", name)
	}
	var opts bson.D
	if spec.Options != nil {
		d, err := jsonDoc(*spec.Options, "集合选项")
		if err != nil {
			return nil, err
		}
		opts = d
	}
	var validator bson.D
	validatorSet := len(bytes.TrimSpace(spec.Validator)) > 0
	if validatorSet {
		d, err := jsonDoc(spec.Validator, "校验规则")
		if err != nil {
			return nil, err
		}
		validator = d
	}
	switch spec.ValidationLevel {
	case "", "strict", "moderate", "off":
	default:
		return nil, fmt.Errorf("校验级别只能是 strict、moderate、off")
	}
	switch spec.ValidationAction {
	case "", "error", "warn", "errorAndLog":
	default:
		return nil, fmt.Errorf("校验动作只能是 error、warn")
	}
	if creating {
		cmd := bson.D{{Key: "create", Value: name}}
		for _, e := range opts {
			cmd = append(cmd, e)
		}
		if len(validator) > 0 {
			cmd = append(cmd, bson.E{Key: "validator", Value: validator})
		}
		if spec.ValidationLevel != "" {
			cmd = append(cmd, bson.E{Key: "validationLevel", Value: spec.ValidationLevel})
		}
		if spec.ValidationAction != "" {
			cmd = append(cmd, bson.E{Key: "validationAction", Value: spec.ValidationAction})
		}
		optText := without(cmd, "create")
		text := dbRef(db) + ".createCollection(" + quoteJSON(name)
		if len(optText) > 0 {
			text += ", " + shellJSON(optText)
		}
		plan.Steps = append(plan.Steps, c.cmdStep(text+")", db, cmd))
	} else {
		// 集合选项与校验规则：collMod
		mod := bson.D{{Key: "collMod", Value: name}}
		cur := bson.D{}
		if current.options != nil {
			_ = bson.Unmarshal(current.options, &cur)
		}
		for _, e := range opts {
			old, has := get(cur, e.Key)
			if has && subsetEqual(e.Value, old) {
				continue
			}
			if createOnly[e.Key] {
				return nil, fmt.Errorf("集合选项 %s 只能在建集合时设置，已有的集合不能修改", e.Key)
			}
			if !modifiable[e.Key] {
				return nil, fmt.Errorf("不支持修改集合选项 %s", e.Key)
			}
			key := e.Key
			if key == "size" {
				key = "cappedSize"
			} else if key == "max" {
				key = "cappedMax"
			}
			mod = append(mod, bson.E{Key: key, Value: e.Value})
		}
		if validatorSet {
			old, _ := get(cur, "validator")
			if canonValue(old) != canonValue(validator) {
				if validator == nil {
					validator = bson.D{}
				}
				mod = append(mod, bson.E{Key: "validator", Value: validator})
			}
		}
		if spec.ValidationLevel != "" {
			old, _ := get(cur, "validationLevel")
			if s, _ := old.(string); s != spec.ValidationLevel && !(s == "" && spec.ValidationLevel == "strict") {
				mod = append(mod, bson.E{Key: "validationLevel", Value: spec.ValidationLevel})
			}
		}
		if spec.ValidationAction != "" {
			old, _ := get(cur, "validationAction")
			if s, _ := old.(string); s != spec.ValidationAction && !(s == "" && spec.ValidationAction == "error") {
				mod = append(mod, bson.E{Key: "validationAction", Value: spec.ValidationAction})
			}
		}
		if len(mod) > 1 {
			plan.Steps = append(plan.Steps, c.cmdStep(dbRef(db)+".runCommand("+shellJSON(mod)+")", db, mod))
		}
	}
	// 索引
	if spec.Indexes != nil {
		existing := map[string]bson.D{}
		if !creating {
			ex, err := c.existingIndexes(ctx, db, name)
			if err != nil {
				return nil, err
			}
			existing = ex
		}
		want := map[string]bool{}
		var creates []bson.D
		for i, ix := range *spec.Indexes {
			sp, err := ix.spec()
			if err != nil {
				return nil, fmt.Errorf("第 %d 个索引：%w", i+1, err)
			}
			nm, _ := get(sp, "name")
			n := nm.(string)
			if n == "_id_" {
				continue
			}
			if want[n] {
				return nil, fmt.Errorf("索引名 %s 重复", n)
			}
			want[n] = true
			old, has := existing[n]
			if !has {
				creates = append(creates, sp)
				continue
			}
			if sameIndex(old, sp) {
				continue
			}
			// 只改了 hidden 或 TTL：collMod
			oldNoHide, newNoHide := without(old, "hidden", "expireAfterSeconds"), without(sp, "hidden", "expireAfterSeconds")
			oldTTL, oldHasTTL := get(old, "expireAfterSeconds")
			newTTL, newHasTTL := get(sp, "expireAfterSeconds")
			if sameIndex(oldNoHide, newNoHide) && oldHasTTL == newHasTTL {
				ixMod := bson.D{{Key: "name", Value: n}}
				oh, _ := get(old, "hidden")
				nh, _ := get(sp, "hidden")
				if truthy(oh) != truthy(nh) {
					ixMod = append(ixMod, bson.E{Key: "hidden", Value: truthy(nh)})
				}
				if newHasTTL && canonValue(oldTTL) != canonValue(newTTL) {
					ixMod = append(ixMod, bson.E{Key: "expireAfterSeconds", Value: newTTL})
				}
				cmd := bson.D{{Key: "collMod", Value: name}, {Key: "index", Value: ixMod}}
				plan.Steps = append(plan.Steps, c.cmdStep(dbRef(db)+".runCommand("+shellJSON(cmd)+")", db, cmd))
				continue
			}
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("索引 %s 的定义变了：先删除再重建，重建完成前查询用不到它", n))
			drop := bson.D{{Key: "dropIndexes", Value: name}, {Key: "index", Value: n}}
			plan.Steps = append(plan.Steps, c.cmdStep(nsRef(db, name)+".dropIndex("+quoteJSON(n)+")", db, drop))
			creates = append(creates, sp)
		}
		var drops []string
		for n := range existing {
			if n != "_id_" && !want[n] {
				drops = append(drops, n)
			}
		}
		sort.Strings(drops)
		for _, n := range drops {
			drop := bson.D{{Key: "dropIndexes", Value: name}, {Key: "index", Value: n}}
			plan.Steps = append(plan.Steps, c.cmdStep(nsRef(db, name)+".dropIndex("+quoteJSON(n)+")", db, drop))
		}
		for _, sp := range creates {
			keys, _ := get(sp, "key")
			text := nsRef(db, name) + ".createIndex(" + shellJSON(keys) + ", " + shellJSON(without(sp, "key")) + ")"
			cmd := bson.D{{Key: "createIndexes", Value: name}, {Key: "indexes", Value: bson.A{sp}}}
			plan.Steps = append(plan.Steps, c.cmdStep(text, db, cmd))
		}
		if len(creates) > 0 {
			plan.Warnings = append(plan.Warnings, "大集合上建索引需要一些时间，期间写入会变慢")
		}
	}
	return plan, nil
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// canonValue 值的比较文本（数字统一类型）。
func canonValue(v any) string {
	b, err := bson.MarshalExtJSON(bson.D{{Key: "v", Value: normNums(v)}}, false, false)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// ---------------- 对象管理动作 ----------------

// PlanAction 实现 driver.ObjectAdmin。
func (c *Conn) PlanAction(ctx context.Context, req driver.ActionRequest) (*driver.Plan, error) {
	str := func(k string) string { v, _ := req.Params[k].(string); return strings.TrimSpace(v) }
	db := req.Database
	switch req.Action {
	case driver.ActNewCollection:
		name := str("name")
		if err := mshell.ValidDBName(db); err != nil {
			return nil, err
		}
		if err := mshell.ValidCollName(name); err != nil {
			return nil, err
		}
		// 可选的集合选项（固定集合、时序、排序规则、聚簇索引、校验规则…）：JSON 文本，字段顺序原样保留
		var opts bson.D
		switch o := req.Params["options"].(type) {
		case string:
			if strings.TrimSpace(o) != "" {
				d, err := extDoc(o)
				if err != nil {
					return nil, fmt.Errorf("集合选项：%w", err)
				}
				opts = d
			}
		case map[string]any:
			b, err := json.Marshal(o)
			if err != nil {
				return nil, err
			}
			if opts, err = extDoc(string(b)); err != nil {
				return nil, fmt.Errorf("集合选项：%w", err)
			}
		case nil:
		default:
			return nil, errors.New("集合选项应该是 JSON 对象")
		}
		cmd := bson.D{{Key: "create", Value: name}}
		for _, e := range opts {
			switch e.Key {
			case "create", "viewOn", "pipeline", "autoIndexId":
				return nil, fmt.Errorf("集合选项里不能有 %s（建视图请在控制台用 db.createView）", e.Key)
			}
			cmd = append(cmd, e)
		}
		if why := mshell.ForbiddenIn(cmd); why != "" {
			return nil, errors.New("不允许：" + why)
		}
		text := dbRef(db) + ".createCollection(" + quoteJSON(name)
		if len(opts) > 0 {
			text += ", " + shellJSON(opts)
		}
		return &driver.Plan{Steps: []driver.PlanStep{c.cmdStep(text+")", db, cmd)}}, nil
	case driver.ActCreateDatabase:
		name, coll := str("name"), str("collection")
		if coll == "" {
			if d, cl, ok := strings.Cut(name, "."); ok {
				name, coll = d, cl
			}
		}
		if err := mshell.ValidDBName(name); err != nil {
			return nil, err
		}
		if coll == "" {
			return nil, errors.New("MongoDB 的库在第一个集合创建时才存在：请同时填写集合名（也可以写成 库名.集合名）")
		}
		if err := mshell.ValidCollName(coll); err != nil {
			return nil, err
		}
		cmd := bson.D{{Key: "create", Value: coll}}
		return &driver.Plan{Steps: []driver.PlanStep{c.cmdStep(dbRef(name)+".createCollection("+quoteJSON(coll)+")", name, cmd)}}, nil
	case driver.ActDropDatabase:
		if systemDBs[db] {
			return nil, fmt.Errorf("不能删除系统库 %s", db)
		}
		if err := mshell.ValidDBName(db); err != nil {
			return nil, err
		}
		cmd := bson.D{{Key: "dropDatabase", Value: 1}}
		return &driver.Plan{Warnings: []string{"删除整个数据库（全部集合、索引与库里的用户），不可撤销"},
			Steps: []driver.PlanStep{c.cmdStep(dbRef(db)+".dropDatabase()", db, cmd)}}, nil
	case driver.ActDrop, driver.ActTruncate, driver.ActRename:
		coll := req.Table
		if coll == "" {
			return nil, errors.New("请指定集合")
		}
		list, err := c.listColls(ctx, db, bson.D{{Key: "name", Value: coll}})
		if err != nil {
			return nil, err
		}
		bucket := false
		if len(list) == 0 {
			files, _ := c.listColls(ctx, db, bson.D{{Key: "name", Value: coll + ".files"}})
			if len(files) == 0 || req.Action != driver.ActDrop {
				return nil, driver.ErrNotFound
			}
			bucket = true
		}
		switch req.Action {
		case driver.ActDrop:
			if bucket {
				var n int64
				if cnt, err := c.db(db).Collection(coll + ".files").EstimatedDocumentCount(ctx); err == nil {
					n = cnt
				}
				return &driver.Plan{Count: &n, Warnings: []string{"删除 GridFS 桶（files 与 chunks 两个集合）与其中全部文件，不可撤销"}, Steps: []driver.PlanStep{
					c.cmdStep(nsRef(db, coll+".files")+".drop()", db, bson.D{{Key: "drop", Value: coll + ".files"}}),
					c.cmdStep(nsRef(db, coll+".chunks")+".drop()", db, bson.D{{Key: "drop", Value: coll + ".chunks"}}),
				}}, nil
			}
			plan := &driver.Plan{Warnings: []string{"删除集合及其全部文档与索引，不可撤销"}}
			if list[0].typ != "view" {
				if n, err := c.db(db).Collection(coll).EstimatedDocumentCount(ctx); err == nil {
					plan.Count = &n
				}
			} else {
				plan.Warnings = []string{"删除视图（不影响源集合的数据）"}
			}
			plan.Steps = []driver.PlanStep{c.cmdStep(nsRef(db, coll)+".drop()", db, bson.D{{Key: "drop", Value: coll}})}
			return plan, nil
		case driver.ActTruncate:
			if list[0].typ == "view" {
				return nil, errors.New("视图不能清空")
			}
			plan := &driver.Plan{Warnings: []string{"删除集合里的全部文档（保留索引与校验规则），不可撤销"}}
			if n, err := c.db(db).Collection(coll).EstimatedDocumentCount(ctx); err == nil {
				plan.Count = &n
			}
			plan.Steps = []driver.PlanStep{{Text: nsRef(db, coll) + ".deleteMany({})", Run: func(ctx context.Context) error {
				if err := c.guardWrite(); err != nil {
					return err
				}
				_, err := c.db(db).Collection(coll).DeleteMany(ctx, bson.D{})
				return c.clean(err)
			}}}
			return plan, nil
		default:
			to := str("new_name")
			if err := mshell.ValidCollName(to); err != nil {
				return nil, err
			}
			if to == coll {
				return &driver.Plan{}, nil
			}
			if list[0].typ == "view" {
				return nil, errors.New("视图不能改名（请删除后用新名字重建）")
			}
			cmd := bson.D{{Key: "renameCollection", Value: db + "." + coll}, {Key: "to", Value: db + "." + to}}
			return &driver.Plan{Steps: []driver.PlanStep{c.cmdStep(nsRef(db, coll)+".renameCollection("+quoteJSON(to)+")", "admin", cmd)}}, nil
		}
	case driver.ActNewIndex:
		coll := req.Table
		if coll == "" {
			return nil, errors.New("请指定集合")
		}
		var keys, opts bson.D
		var d bson.D
		switch body := req.Params["body"].(type) {
		case string:
			// JSON 文本：字段顺序原样保留（复合索引的键顺序有意义）
			v, err := extDoc(body)
			if err != nil {
				return nil, err
			}
			d = v
		case map[string]any:
			// 已经解码成对象的参数丢了字段顺序：只接受单个字段的索引键
			k := body
			if inner, ok := body["keys"].(map[string]any); ok {
				k = inner
			}
			if len(k) > 1 {
				return nil, errors.New("复合索引的键顺序有意义：请把 body 作为 JSON 文本传入（或在集合结构页里新建索引）")
			}
			b, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			if d, err = extDoc(string(b)); err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("请填写索引键，例如 {\"age\": 1}")
		}
		if k, ok := get(d, "keys"); ok {
			if kd, ok := k.(bson.D); ok {
				keys, opts = kd, without(d, "keys")
			}
		}
		if keys == nil {
			keys = d
		}
		if len(keys) == 0 {
			return nil, errors.New("请填写索引键，例如 {\"age\": 1}")
		}
		spec := bson.D{{Key: "key", Value: keys}}
		name := str("name")
		if name == "" {
			name = indexName(keys)
		}
		spec = append(spec, bson.E{Key: "name", Value: name})
		for _, e := range opts {
			if e.Key != "name" && e.Key != "key" {
				spec = append(spec, e)
			}
		}
		if why := mshell.ForbiddenIn(spec); why != "" {
			return nil, errors.New("不允许：" + why)
		}
		cmd := bson.D{{Key: "createIndexes", Value: coll}, {Key: "indexes", Value: bson.A{spec}}}
		text := nsRef(db, coll) + ".createIndex(" + shellJSON(keys) + ", " + shellJSON(without(spec, "key")) + ")"
		return &driver.Plan{Steps: []driver.PlanStep{c.cmdStep(text, db, cmd)}}, nil
	}
	return nil, driver.ErrUnsupported
}

// mongoErrCode 取命令错误的错误码（没有为 0）。
func mongoErrCode(err error) int32 {
	var ce mongo.CommandError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return 0
}

var (
	_ driver.Designer    = (*Conn)(nil)
	_ driver.ObjectAdmin = (*Conn)(nil)
)
