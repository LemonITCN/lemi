package mshell

import "go.mongodb.org/mongo-driver/v2/bson"

// bsonForbidden 在 BSON 值（bson.D、bson.A、bson.M、bson.Raw）里找一律禁止的键。
func bsonForbidden(v any, depth int) string {
	if depth > maxDepth*2 {
		return "嵌套层数太多"
	}
	switch x := v.(type) {
	case bson.D:
		for _, e := range x {
			if why, ok := forbiddenKeys[e.Key]; ok {
				return why
			}
			if why := bsonForbidden(e.Value, depth+1); why != "" {
				return why
			}
		}
	case bson.M:
		for k, e := range x {
			if why, ok := forbiddenKeys[k]; ok {
				return why
			}
			if why := bsonForbidden(e, depth+1); why != "" {
				return why
			}
		}
	case bson.A:
		for _, e := range x {
			if why := bsonForbidden(e, depth+1); why != "" {
				return why
			}
		}
	case []any:
		for _, e := range x {
			if why := bsonForbidden(e, depth+1); why != "" {
				return why
			}
		}
	case map[string]any:
		for k, e := range x {
			if why, ok := forbiddenKeys[k]; ok {
				return why
			}
			if why := bsonForbidden(e, depth+1); why != "" {
				return why
			}
		}
	case bson.Raw:
		return rawForbidden(x, depth)
	}
	return ""
}

func rawForbidden(r bson.Raw, depth int) string {
	if depth > maxDepth*2 {
		return "嵌套层数太多"
	}
	elems, err := r.Elements()
	if err != nil {
		return ""
	}
	for _, e := range elems {
		k := e.Key()
		if why, ok := forbiddenKeys[k]; ok {
			return why
		}
		v := e.Value()
		switch v.Type {
		case bson.TypeEmbeddedDocument, bson.TypeArray:
			if why := rawForbidden(bson.Raw(v.Value), depth+1); why != "" {
				return why
			}
		}
	}
	return ""
}
