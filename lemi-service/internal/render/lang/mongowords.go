package lang

import (
	"strings"
	"sync"
)

// Mongo shell 的方法、构造函数、操作符表（补全、参数提示、着色用）。

const mongoCollMethodSigs = `
find(filter, projection, options)
findOne(filter, projection, options)
aggregate(pipeline, options)
countDocuments(filter, options)
estimatedDocumentCount(options)
distinct(field, filter, options)
insertOne(document, options)
insertMany(documents, options)
updateOne(filter, update, options)
updateMany(filter, update, options)
replaceOne(filter, replacement, options)
deleteOne(filter, options)
deleteMany(filter, options)
findOneAndUpdate(filter, update, options)
findOneAndReplace(filter, replacement, options)
findOneAndDelete(filter, options)
bulkWrite(operations, options)
createIndex(keys, options)
createIndexes(keyPatterns, options)
dropIndex(index)
dropIndexes(indexes)
getIndexes()
hideIndex(index)
unhideIndex(index)
drop(options)
renameCollection(newName, dropTarget)
stats(options)
explain(verbosity)
watch(pipeline, options)
count(filter, options)
validate(options)
isCapped()
dataSize()
storageSize()
totalSize()
totalIndexSize()
latencyStats(options)
getShardDistribution()
insert(document, options)
update(filter, update, options)
remove(filter, justOne)
`

const mongoCursorMethodSigs = `
sort(sort)
limit(n)
skip(n)
project(projection)
projection(projection)
count()
size()
toArray()
pretty()
hint(index)
explain(verbosity)
batchSize(size)
collation(collation)
comment(comment)
maxTimeMS(ms)
forEach(callback)
map(callback)
next()
hasNext()
itcount()
allowDiskUse(allow)
min(indexBounds)
max(indexBounds)
readPref(mode, tagSet)
returnKey(enabled)
showRecordId(enabled)
noCursorTimeout()
close()
isExhausted()
tailable(awaitData)
`

const mongoDBMethodSigs = `
getCollection(name)
getCollectionNames()
getCollectionInfos(filter, options)
createCollection(name, options)
createView(name, source, pipeline, options)
runCommand(command)
adminCommand(command)
stats(scale)
dropDatabase()
getName()
getSiblingDB(name)
aggregate(pipeline, options)
currentOp(filter)
killOp(opid)
serverStatus()
version()
hostInfo()
getUsers()
createUser(user)
dropUser(username)
updateUser(username, update)
getRoles(options)
createRole(role)
grantRolesToUser(username, roles)
revokeRolesFromUser(username, roles)
getProfilingStatus()
setProfilingLevel(level, options)
fsyncLock()
fsyncUnlock()
hello()
isMaster()
listCommands()
commandHelp(command)
watch(pipeline, options)
getMongo()
printCollectionStats()
`

const mongoCtorSigs = `
ObjectId(hex)
ISODate(isoString)
Date(value)
NumberLong(value)
NumberInt(value)
NumberDecimal(value)
Decimal128(value)
Timestamp(seconds, increment)
UUID(uuid)
BinData(subtype, base64)
HexData(subtype, hex)
MinKey()
MaxKey()
RegExp(pattern, flags)
Code(code)
DBRef(collection, id)
`

var mongoQueryTop = []string{"$and", "$or", "$nor", "$expr", "$text", "$jsonSchema", "$comment", "$where"}

var mongoQueryField = []string{"$eq", "$ne", "$gt", "$gte", "$lt", "$lte", "$in", "$nin", "$exists", "$type", "$regex",
	"$options", "$not", "$elemMatch", "$size", "$all", "$mod", "$bitsAllSet", "$bitsAllClear", "$bitsAnySet",
	"$bitsAnyClear", "$geoWithin", "$geoIntersects", "$near", "$nearSphere", "$geometry", "$maxDistance", "$minDistance",
	"$box", "$center", "$centerSphere", "$polygon"}

var mongoUpdateOps = []string{"$set", "$unset", "$inc", "$mul", "$rename", "$setOnInsert", "$min", "$max", "$currentDate",
	"$push", "$pull", "$pullAll", "$addToSet", "$pop", "$bit"}

var mongoUpdateMods = []string{"$each", "$position", "$slice", "$sort"}

var mongoStages = []string{"$match", "$group", "$project", "$sort", "$limit", "$skip", "$unwind", "$lookup", "$addFields",
	"$set", "$unset", "$count", "$facet", "$bucket", "$bucketAuto", "$sortByCount", "$replaceRoot", "$replaceWith",
	"$sample", "$out", "$merge", "$geoNear", "$graphLookup", "$unionWith", "$densify", "$fill", "$setWindowFields",
	"$redact", "$indexStats", "$collStats", "$documents", "$changeStream", "$search", "$searchMeta", "$vectorSearch"}

var mongoAccumulators = []string{"$sum", "$avg", "$min", "$max", "$first", "$last", "$push", "$addToSet", "$count",
	"$stdDevPop", "$stdDevSamp", "$mergeObjects", "$top", "$bottom", "$topN", "$bottomN", "$firstN", "$lastN", "$maxN",
	"$minN", "$median", "$percentile"}

var mongoExprOps = []string{"$add", "$subtract", "$multiply", "$divide", "$mod", "$abs", "$ceil", "$floor", "$round",
	"$trunc", "$sqrt", "$pow", "$exp", "$ln", "$log", "$log10", "$concat", "$substr", "$substrCP", "$substrBytes",
	"$toUpper", "$toLower", "$trim", "$ltrim", "$rtrim", "$split", "$strLenCP", "$indexOfCP", "$regexMatch", "$regexFind",
	"$replaceOne", "$replaceAll", "$dateToString", "$dateFromString", "$dateAdd", "$dateSubtract", "$dateDiff",
	"$dateTrunc", "$year", "$month", "$dayOfMonth", "$dayOfWeek", "$dayOfYear", "$hour", "$minute", "$second",
	"$millisecond", "$week", "$isoWeek", "$cond", "$ifNull", "$switch", "$eq", "$ne", "$gt", "$gte", "$lt", "$lte",
	"$cmp", "$and", "$or", "$not", "$in", "$size", "$arrayElemAt", "$first", "$last", "$filter", "$map", "$reduce",
	"$slice", "$concatArrays", "$reverseArray", "$isArray", "$range", "$zip", "$objectToArray", "$arrayToObject",
	"$mergeObjects", "$getField", "$setField", "$let", "$literal", "$toString", "$toInt", "$toLong", "$toDouble",
	"$toDecimal", "$toDate", "$toObjectId", "$toBool", "$convert", "$type", "$setUnion", "$setIntersection",
	"$setDifference", "$setEquals", "$sum", "$avg", "$min", "$max"}

var mongoStageKeys = map[string][]string{
	"$lookup":          {"from", "localField", "foreignField", "as", "let", "pipeline"},
	"$unwind":          {"path", "includeArrayIndex", "preserveNullAndEmptyArrays"},
	"$bucket":          {"groupBy", "boundaries", "default", "output"},
	"$bucketAuto":      {"groupBy", "buckets", "output", "granularity"},
	"$merge":           {"into", "on", "let", "whenMatched", "whenNotMatched"},
	"$sample":          {"size"},
	"$replaceRoot":     {"newRoot"},
	"$unionWith":       {"coll", "pipeline"},
	"$graphLookup":     {"from", "startWith", "connectFromField", "connectToField", "as", "maxDepth", "depthField", "restrictSearchWithMatch"},
	"$setWindowFields": {"partitionBy", "sortBy", "output"},
	"$geoNear":         {"near", "distanceField", "maxDistance", "minDistance", "query", "spherical", "key", "includeLocs"},
	"$densify":         {"field", "partitionByFields", "range"},
	"$fill":            {"partitionBy", "partitionByFields", "sortBy", "output"},
	"$dateToString":    {"date", "format", "timezone", "onNull"},
	"$cond":            {"if", "then", "else"},
	"$filter":          {"input", "as", "cond", "limit"},
	"$map":             {"input", "as", "in"},
	"$reduce":          {"input", "initialValue", "in"},
	"$switch":          {"branches", "default"},
	"$let":             {"vars", "in"},
	"$convert":         {"input", "to", "onError", "onNull"},
	"$regexMatch":      {"input", "regex", "options"},
	"$dateFromString":  {"dateString", "format", "timezone", "onError", "onNull"},
	"$text":            {"$search", "$language", "$caseSensitive", "$diacriticSensitive"},
}

var mongoIndexOptions = []string{"unique", "name", "sparse", "expireAfterSeconds", "partialFilterExpression", "background",
	"collation", "hidden", "weights", "default_language", "wildcardProjection"}

var mongoWriteOptions = []string{"upsert", "arrayFilters", "collation", "hint", "writeConcern", "let", "comment",
	"returnDocument", "projection", "sort", "bypassDocumentValidation", "ordered"}

var mongoFindOptions = []string{"sort", "limit", "skip", "projection", "hint", "collation", "maxTimeMS", "allowDiskUse",
	"batchSize", "comment", "readConcern", "readPreference", "min", "max", "returnKey", "showRecordId"}

var mongoShellCmds = []string{"show dbs", "show databases", "show collections", "show tables", "show users", "show roles",
	"show profile", "use", "it", "exit", "help"}

var jsKeywords = wordSetCase(`true false null undefined new function return var let const this typeof instanceof in of
if else for while do switch case break continue try catch finally throw class extends await async yield delete void NaN
Infinity`)

func wordSetCase(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

type mongoTables struct {
	coll, cursor, db, ctor map[string]fnSig
	collList, cursorList   []fnSig
	dbList, ctorList       []fnSig
}

var (
	mongoOnce sync.Once
	mongoTbl  mongoTables
)

func mongoWords() *mongoTables {
	mongoOnce.Do(func() {
		parse := func(s string) (map[string]fnSig, []fnSig) {
			_, l := parseFuncs(s)
			// 方法名区分大小写：用原名做键
			out := map[string]fnSig{}
			for _, f := range l {
				out[f.Name] = f
			}
			return out, l
		}
		mongoTbl.coll, mongoTbl.collList = parse(mongoCollMethodSigs)
		mongoTbl.cursor, mongoTbl.cursorList = parse(mongoCursorMethodSigs)
		mongoTbl.db, mongoTbl.dbList = parse(mongoDBMethodSigs)
		mongoTbl.ctor, mongoTbl.ctorList = parse(mongoCtorSigs)
	})
	return &mongoTbl
}

// 返回游标的集合方法。
var mongoCursorReturning = map[string]bool{"find": true, "aggregate": true, "watch": true, "listIndexes": true}
