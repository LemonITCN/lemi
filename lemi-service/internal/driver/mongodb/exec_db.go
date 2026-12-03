package mongodb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// 库方法与 rs.* / sh.*（docs/drivers/mongodb.md §5.2）。

func (o *op) dbMethod(ctx context.Context) (*driver.Result, error) {
	m := o.st.Method()
	if !mshell.DBMethod(m) {
		return nil, fmt.Errorf("不支持库方法 %s()", m)
	}
	if len(o.st.Calls) > 1 && m != "aggregate" {
		return nil, fmt.Errorf("%s() 后面不能再接方法", m)
	}
	db := o.db
	cmd := func(c bson.D) (*driver.Result, error) {
		raw, err := o.runWrite(ctx, db, c)
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	read := func(dbn string, c bson.D) (*driver.Result, error) {
		raw, err := o.runRead(ctx, dbn, c)
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	str := func(i int, what string) (string, error) { return asString(o.arg(i), what) }
	switch m {
	case "getCollectionNames":
		names, err := o.s.c.db(db).ListCollectionNames(ctx, bson.D{}, options.ListCollections().SetAuthorizedCollections(true))
		if err != nil {
			return nil, err
		}
		sort.Strings(names)
		a := bson.A{}
		for _, n := range names {
			a = append(a, n)
		}
		return valueResult(a)
	case "getCollectionInfos":
		filter, err := asDoc(o.arg(0), "过滤条件")
		if err != nil {
			return nil, err
		}
		lo := options.ListCollections()
		if od, ok := o.arg(1).(bson.D); ok {
			if v, ok := get(od, "nameOnly"); ok {
				lo.SetNameOnly(truthy(v))
			}
			if v, ok := get(od, "authorizedCollections"); ok {
				lo.SetAuthorizedCollections(truthy(v))
			}
		}
		cur, err := o.s.c.db(db).ListCollections(ctx, filter, lo)
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &cursorSource{cur: cur}, db, "", o.first)
	case "createCollection":
		name, err := str(0, "集合名")
		if err != nil {
			return nil, err
		}
		if err := mshell.ValidCollName(name); err != nil {
			return nil, err
		}
		c := bson.D{{Key: "create", Value: name}}
		if od, err := optDoc(o.arg(1), "选项"); err != nil {
			return nil, err
		} else {
			c = append(c, od...)
		}
		return cmd(c)
	case "createView":
		name, err := str(0, "视图名")
		if err != nil {
			return nil, err
		}
		source, err := str(1, "源集合")
		if err != nil {
			return nil, err
		}
		pipeline, err := asArray(o.arg(2), "聚合管道")
		if err != nil {
			return nil, err
		}
		c := bson.D{{Key: "create", Value: name}, {Key: "viewOn", Value: source}, {Key: "pipeline", Value: pipeline}}
		if od, err := optDoc(o.arg(3), "选项"); err != nil {
			return nil, err
		} else {
			c = append(c, od...)
		}
		return cmd(c)
	case "dropDatabase":
		return cmd(bson.D{{Key: "dropDatabase", Value: 1}})
	case "stats":
		c := bson.D{{Key: "dbStats", Value: 1}}
		switch x := o.arg(0).(type) {
		case bson.D:
			c = append(c, x...)
		case int32, int64, float64:
			c = append(c, bson.E{Key: "scale", Value: x})
		}
		return read(db, c)
	case "getName":
		return textResult(db), nil
	case "version":
		raw, err := o.runRead(ctx, "admin", bson.D{{Key: "buildInfo", Value: 1}})
		if err != nil {
			return nil, err
		}
		v, _ := raw.Lookup("version").StringValueOK()
		return textResult(v), nil
	case "serverStatus":
		c := bson.D{{Key: "serverStatus", Value: 1}}
		if od, ok := o.arg(0).(bson.D); ok {
			c = append(c, od...)
		}
		return read("admin", c)
	case "hostInfo":
		return read("admin", bson.D{{Key: "hostInfo", Value: 1}})
	case "serverBuildInfo":
		return read("admin", bson.D{{Key: "buildInfo", Value: 1}})
	case "serverCmdLineOpts":
		return read("admin", bson.D{{Key: "getCmdLineOpts", Value: 1}})
	case "hello":
		return read(db, bson.D{{Key: "hello", Value: 1}})
	case "isMaster":
		return read(db, bson.D{{Key: "isMaster", Value: 1}})
	case "currentOp":
		spec := bson.D{{Key: "allUsers", Value: true}}
		var match bson.D
		switch x := o.arg(0).(type) {
		case bool:
			spec = append(spec, bson.E{Key: "idleConnections", Value: x})
		case bson.D:
			for _, e := range x {
				if e.Key == "$all" || e.Key == "$ownOps" {
					if e.Key == "$all" {
						spec = append(spec, bson.E{Key: "idleConnections", Value: truthy(e.Value)})
					}
					if e.Key == "$ownOps" {
						spec = set(spec, "allUsers", !truthy(e.Value))
					}
					continue
				}
				match = append(match, e)
			}
		}
		pipeline := bson.A{bson.D{{Key: "$currentOp", Value: spec}}}
		if len(match) > 0 {
			pipeline = append(pipeline, bson.D{{Key: "$match", Value: match}})
		}
		c := bson.D{{Key: "aggregate", Value: 1}, {Key: "pipeline", Value: pipeline}, {Key: "cursor", Value: bson.D{}}}
		cur, err := o.s.c.db("admin").RunCommandCursor(ctx, c, options.RunCmd().SetReadPreference(readpref.Primary()))
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &cursorSource{cur: cur}, "admin", "", o.first)
	case "killOp":
		if o.arg(0) == nil {
			return nil, errors.New("killOp 需要操作编号 opid")
		}
		raw, err := o.runWrite(ctx, "admin", bson.D{{Key: "killOp", Value: 1}, {Key: "op", Value: o.arg(0)}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "getProfilingStatus":
		return read(db, bson.D{{Key: "profile", Value: -1}})
	case "setProfilingLevel":
		level, err := asInt(o.arg(0), "级别")
		if err != nil {
			return nil, err
		}
		c := bson.D{{Key: "profile", Value: level}}
		switch x := o.arg(1).(type) {
		case bson.D:
			c = append(c, x...)
		case int32, int64, float64:
			c = append(c, bson.E{Key: "slowms", Value: x})
		}
		return cmd(c)
	case "getLogComponents":
		return read("admin", bson.D{{Key: "getParameter", Value: 1}, {Key: "logComponentVerbosity", Value: 1}})
	case "aggregate":
		c, writes, err := o.aggregateCmd(int32(1), o.args)
		if err != nil {
			return nil, err
		}
		return o.runAggregate(ctx, db, c, writes, "")
	case "runCommand", "adminCommand":
		target := db
		if m == "adminCommand" {
			target = "admin"
		}
		var c bson.D
		switch x := o.arg(0).(type) {
		case string:
			c = bson.D{{Key: x, Value: 1}}
		case bson.D:
			c = x
		default:
			return nil, fmt.Errorf("%s 的参数应该是命令对象，例如 {ping: 1}", m)
		}
		if len(c) == 0 {
			return nil, errors.New("命令为空")
		}
		info := mshell.ClassifyStmt(o.st)
		rp := readpref.Primary()
		if info.Kind == sqlclass.Read {
			rp = o.s.readPref()
		}
		if strings.EqualFold(c[0].Key, "usersInfo") || strings.EqualFold(c[0].Key, "rolesInfo") {
			c = without(c, "showCredentials") // 口令哈希不显示
		}
		raw, err := o.s.c.db(target).RunCommand(ctx, c, options.RunCmd().SetReadPreference(rp)).Raw()
		if err != nil {
			return nil, err
		}
		// 返回游标的命令：只显示第一批，并关闭服务器端的游标
		if id, err := raw.LookupErr("cursor", "id"); err == nil {
			if cid, ok := id.AsInt64OK(); ok && cid != 0 {
				ns, _ := raw.Lookup("cursor", "ns").StringValueOK()
				if _, coll, ok := strings.Cut(ns, "."); ok {
					_ = o.s.c.db(target).RunCommand(ctx, bson.D{{Key: "killCursors", Value: coll}, {Key: "cursors", Value: bson.A{cid}}}).Err()
				}
			}
		}
		return docResult(raw), nil
	case "getUsers":
		c := bson.D{{Key: "usersInfo", Value: 1}}
		if od, ok := o.arg(0).(bson.D); ok {
			for _, e := range od {
				if e.Key == "filter" {
					c = append(c, e)
				}
			}
		}
		raw, err := o.runRead(ctx, db, c)
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &sliceSource{docs: arrayDocs(raw, "users")}, db, "", o.first)
	case "getUser":
		name, err := str(0, "用户名")
		if err != nil {
			return nil, err
		}
		raw, err := o.runRead(ctx, db, bson.D{{Key: "usersInfo", Value: name}})
		if err != nil {
			return nil, err
		}
		docs := arrayDocs(raw, "users")
		if len(docs) == 0 {
			return valueResult(nil)
		}
		return docResult(docs[0]), nil
	case "getRoles":
		c := bson.D{{Key: "rolesInfo", Value: 1}}
		if od, ok := o.arg(0).(bson.D); ok {
			for _, e := range od {
				if e.Key == "showPrivileges" || e.Key == "showBuiltinRoles" || e.Key == "showAuthenticationRestrictions" {
					c = append(c, e)
				}
			}
		}
		raw, err := o.runRead(ctx, db, c)
		if err != nil {
			return nil, err
		}
		return o.s.rowsResult(ctx, &sliceSource{docs: arrayDocs(raw, "roles")}, db, "", o.first)
	case "getRole":
		name, err := str(0, "角色名")
		if err != nil {
			return nil, err
		}
		c := bson.D{{Key: "rolesInfo", Value: name}}
		if od, ok := o.arg(1).(bson.D); ok {
			c = append(c, od...)
		}
		raw, err := o.runRead(ctx, db, c)
		if err != nil {
			return nil, err
		}
		docs := arrayDocs(raw, "roles")
		if len(docs) == 0 {
			return valueResult(nil)
		}
		return docResult(docs[0]), nil
	case "createUser":
		spec, err := asDoc(o.arg(0), "用户定义")
		if err != nil {
			return nil, err
		}
		name, ok := get(spec, "user")
		if !ok {
			return nil, errors.New("createUser 需要 user 字段")
		}
		c := bson.D{{Key: "createUser", Value: name}}
		for _, e := range spec {
			if e.Key != "user" {
				c = append(c, e)
			}
		}
		if _, ok := get(c, "roles"); !ok {
			c = append(c, bson.E{Key: "roles", Value: bson.A{}})
		}
		return cmd(c)
	case "updateUser":
		name, err := str(0, "用户名")
		if err != nil {
			return nil, err
		}
		spec, err := asDoc(o.arg(1), "修改内容")
		if err != nil {
			return nil, err
		}
		return cmd(append(bson.D{{Key: "updateUser", Value: name}}, spec...))
	case "changeUserPassword":
		name, err := str(0, "用户名")
		if err != nil {
			return nil, err
		}
		pwd, err := str(1, "口令")
		if err != nil {
			return nil, err
		}
		return cmd(bson.D{{Key: "updateUser", Value: name}, {Key: "pwd", Value: pwd}})
	case "dropUser":
		name, err := str(0, "用户名")
		if err != nil {
			return nil, err
		}
		return cmd(bson.D{{Key: "dropUser", Value: name}})
	case "dropAllUsers":
		return cmd(bson.D{{Key: "dropAllUsersFromDatabase", Value: 1}})
	case "grantRolesToUser", "revokeRolesFromUser", "grantRolesToRole", "revokeRolesFromRole", "grantPrivilegesToRole", "revokePrivilegesFromRole":
		name, err := str(0, "名称")
		if err != nil {
			return nil, err
		}
		list, err := asArray(o.arg(1), "列表")
		if err != nil {
			return nil, err
		}
		field := "roles"
		if strings.Contains(m, "Privileges") {
			field = "privileges"
		}
		return cmd(bson.D{{Key: m, Value: name}, {Key: field, Value: list}})
	case "createRole":
		spec, err := asDoc(o.arg(0), "角色定义")
		if err != nil {
			return nil, err
		}
		name, ok := get(spec, "role")
		if !ok {
			return nil, errors.New("createRole 需要 role 字段")
		}
		c := bson.D{{Key: "createRole", Value: name}}
		for _, e := range spec {
			if e.Key != "role" {
				c = append(c, e)
			}
		}
		for _, k := range []string{"privileges", "roles"} {
			if _, ok := get(c, k); !ok {
				c = append(c, bson.E{Key: k, Value: bson.A{}})
			}
		}
		return cmd(c)
	case "updateRole":
		name, err := str(0, "角色名")
		if err != nil {
			return nil, err
		}
		spec, err := asDoc(o.arg(1), "修改内容")
		if err != nil {
			return nil, err
		}
		return cmd(append(bson.D{{Key: "updateRole", Value: name}}, spec...))
	case "dropRole":
		name, err := str(0, "角色名")
		if err != nil {
			return nil, err
		}
		return cmd(bson.D{{Key: "dropRole", Value: name}})
	case "dropAllRoles":
		return cmd(bson.D{{Key: "dropAllRolesFromDatabase", Value: 1}})
	case "fsyncLock":
		raw, err := o.runWrite(ctx, "admin", bson.D{{Key: "fsync", Value: 1}, {Key: "lock", Value: true}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "fsyncUnlock":
		raw, err := o.runWrite(ctx, "admin", bson.D{{Key: "fsyncUnlock", Value: 1}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	return nil, fmt.Errorf("不支持库方法 %s()", m)
}

// rs.* 副本集。
func (o *op) rs(ctx context.Context) (*driver.Result, error) {
	if len(o.st.Calls) > 1 {
		return nil, fmt.Errorf("rs.%s() 后面不能再接方法", o.st.Method())
	}
	switch o.st.Method() {
	case "status":
		raw, err := o.runRead(ctx, "admin", bson.D{{Key: "replSetGetStatus", Value: 1}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "conf", "config":
		raw, err := o.runRead(ctx, "admin", bson.D{{Key: "replSetGetConfig", Value: 1}})
		if err != nil {
			return nil, err
		}
		if v, err := raw.LookupErr("config"); err == nil {
			if d, ok := v.DocumentOK(); ok {
				return docResult(d), nil
			}
		}
		return docResult(raw), nil
	case "hello", "isMaster":
		raw, err := o.runRead(ctx, "admin", bson.D{{Key: o.st.Method(), Value: 1}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	case "stepDown":
		secs := int64(60)
		if v := o.arg(0); v != nil {
			n, err := asInt(v, "秒数")
			if err != nil {
				return nil, err
			}
			secs = n
		}
		raw, err := o.runWrite(ctx, "admin", bson.D{{Key: "replSetStepDown", Value: secs}})
		if err != nil {
			return nil, err
		}
		return docResult(raw), nil
	}
	return nil, fmt.Errorf("不支持 rs.%s()（支持 status、conf、hello、stepDown）", o.st.Method())
}

// sh.status()：分片与均衡器概况。
func (o *op) sh(ctx context.Context) (*driver.Result, error) {
	if o.st.Method() != "status" || len(o.st.Calls) > 1 {
		return nil, fmt.Errorf("不支持 sh.%s()（支持 status）", o.st.Method())
	}
	shards, err := o.runRead(ctx, "admin", bson.D{{Key: "listShards", Value: 1}})
	if err != nil {
		return nil, err
	}
	out := bson.D{{Key: "shards", Value: shards.Lookup("shards")}}
	if bal, err := o.runRead(ctx, "admin", bson.D{{Key: "balancerStatus", Value: 1}}); err == nil {
		out = append(out, bson.E{Key: "balancer", Value: bal})
	}
	return valueResult(out)
}
