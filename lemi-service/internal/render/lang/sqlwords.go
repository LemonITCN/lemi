package lang

import (
	"sort"
	"strings"
	"sync"
)

// 各方言的关键字、类型、保留字与内置函数表。
//   - reserved：不能直接当标识符的保留字，格式化时总是改大小写；
//   - keywords：着色与补全用的关键字（保留字 + 常用非保留字，刻意不收 name、status、type、value 这类常见列名）；
//   - types：数据类型；
//   - funcs：内置函数与参数签名（参数提示、补全、格式化时识别函数调用）。

const sqlCommonReserved = `ALL ALTER AND ANY AS ASC BETWEEN BOTH BY CASE CAST CHECK COLLATE COLUMN CONSTRAINT CREATE CROSS
CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP CURRENT_USER DEFAULT DELETE DESC DISTINCT DROP ELSE EXCEPT EXISTS FALSE FETCH
FOR FOREIGN FROM GRANT GROUP HAVING IN INNER INSERT INTERSECT INTO IS JOIN LEADING LEFT LIKE LIMIT NATURAL NOT NULL ON OR
ORDER OUTER PRIMARY REFERENCES RIGHT SELECT SET TABLE THEN TO TRAILING TRUE UNION UNIQUE UPDATE USING VALUES WHEN WHERE WITH`

const mysqlReserved = sqlCommonReserved + `
ACCESSIBLE ADD ANALYZE ASENSITIVE BEFORE BIGINT BINARY BLOB CALL CASCADE CHANGE CHAR CHARACTER CONDITION CONTINUE CONVERT
CUBE CUME_DIST CURSOR DATABASE DATABASES DAY_HOUR DAY_MICROSECOND DAY_MINUTE DAY_SECOND DEC DECIMAL DECLARE DELAYED
DENSE_RANK DESCRIBE DETERMINISTIC DISTINCTROW DIV DOUBLE DUAL EACH ELSEIF EMPTY ENCLOSED ESCAPED EXIT EXPLAIN FIRST_VALUE
FLOAT FLOAT4 FLOAT8 FORCE FULLTEXT FUNCTION GENERATED GET GROUPING GROUPS HIGH_PRIORITY HOUR_MICROSECOND HOUR_MINUTE
HOUR_SECOND IF IGNORE INDEX INFILE INOUT INSENSITIVE INT INT1 INT2 INT3 INT4 INT8 INTEGER INTERVAL ITERATE JSON_TABLE KEY
KEYS KILL LAG LAST_VALUE LATERAL LEAD LEAVE LINEAR LINES LOAD LOCALTIME LOCALTIMESTAMP LOCK LONG LONGBLOB LONGTEXT LOOP
LOW_PRIORITY MATCH MAXVALUE MEDIUMBLOB MEDIUMINT MEDIUMTEXT MIDDLEINT MINUTE_MICROSECOND MINUTE_SECOND MOD MODIFIES
NO_WRITE_TO_BINLOG NTH_VALUE NTILE NUMERIC OF OPTIMIZE OPTIMIZER_COSTS OPTION OPTIONALLY OUT OUTFILE OVER PARTITION
PERCENT_RANK PRECISION PROCEDURE PURGE RANGE RANK READ READS READ_WRITE REAL RECURSIVE REGEXP RELEASE RENAME REPEAT
REPLACE REQUIRE RESIGNAL RESTRICT RETURN REVOKE RLIKE ROW ROWS ROW_NUMBER SCHEMA SCHEMAS SECOND_MICROSECOND SENSITIVE
SEPARATOR SHOW SIGNAL SMALLINT SPATIAL SPECIFIC SQL SQLEXCEPTION SQLSTATE SQLWARNING SQL_BIG_RESULT SQL_CALC_FOUND_ROWS
SQL_SMALL_RESULT SSL STARTING STORED STRAIGHT_JOIN SYSTEM TERMINATED TINYBLOB TINYINT TINYTEXT TRIGGER UNDO UNLOCK
UNSIGNED USAGE USE UTC_DATE UTC_TIME UTC_TIMESTAMP VARBINARY VARCHAR VARCHARACTER VARYING VIRTUAL WHILE WINDOW WRITE XOR
YEAR_MONTH ZEROFILL`

const mysqlKeywords = mysqlReserved + `
ACTION AFTER AGAINST ALGORITHM AT AUTO_INCREMENT AVG_ROW_LENGTH BEGIN BTREE CASCADED CHAIN CHARSET CHECKSUM CLOSE COLUMNS
COLUMN_FORMAT COMMENT COMMIT COMMITTED COMPACT COMPRESSED COMPRESSION CONCURRENT CONNECTION CONSISTENT CONTAINS DAY
DEALLOCATE DEFINER DELAY_KEY_WRITE DIRECTORY DISABLE DISCARD DO DUMPFILE DUPLICATE DYNAMIC ENABLE END ENDS ENGINE ENGINES
ERRORS ESCAPE EVENT EVENTS EVERY EXCHANGE EXECUTE EXPANSION EXTENDED FIELDS FIRST FIXED FLUSH FOLLOWING FORMAT FULL GLOBAL
GRANTS HANDLER HASH HELP HOSTS HOUR IDENTIFIED INDEXES INVISIBLE INVOKER ISOLATION KEY_BLOCK_SIZE LANGUAGE LAST LESS
LOCAL LOGS MASTER MAX_ROWS MERGE MICROSECOND MINUTE MIN_ROWS MODE MODIFY MONTH NAMES NO NONE NULLS OFFSET ONLY OPEN
OPTIONS OWNER PACK_KEYS PARSER PARTIAL PARTITIONS PASSWORD PERSIST PERSIST_ONLY PLUGINS PRECEDING PREPARE PRESERVE
PRIVILEGES PROCESSLIST PROFILE PROFILES QUARTER QUICK REBUILD RECOVER REDUNDANT REMOVE REORGANIZE REPAIR REPEATABLE
REPLICA RESET RESTART RESUME RETURNS REUSE ROLE ROLLBACK ROLLUP ROUTINE ROW_FORMAT SAVEPOINT SCHEDULE SECOND SECURITY
SERIALIZABLE SESSION SHARE SHUTDOWN SIGNED SIMPLE SLAVE SNAPSHOT SOME SQL_BUFFER_RESULT SQL_CACHE SQL_NO_CACHE START STARTS
STOP STORAGE SUBPARTITION SUSPEND TABLES TABLESPACE TEMPORARY TEMPTABLE THAN TRANSACTION TRIGGERS TRUNCATE UNBOUNDED
UNCOMMITTED UNDEFINED UNINSTALL UNKNOWN UNTIL UPGRADE VALIDATION VARIABLES VIEW VISIBLE WARNINGS WEEK WITHOUT WORK WRAPPER
XA DELIMITER`

const mysqlTypes = `BIT TINYINT SMALLINT MEDIUMINT INT INTEGER BIGINT DECIMAL DEC NUMERIC FIXED FLOAT DOUBLE REAL BOOL BOOLEAN DATE
DATETIME TIMESTAMP TIME YEAR CHAR VARCHAR BINARY VARBINARY TINYBLOB BLOB MEDIUMBLOB LONGBLOB TINYTEXT TEXT MEDIUMTEXT
LONGTEXT ENUM SET JSON GEOMETRY POINT LINESTRING POLYGON MULTIPOINT MULTILINESTRING MULTIPOLYGON GEOMETRYCOLLECTION SERIAL
NCHAR NVARCHAR`

const pgReserved = sqlCommonReserved + `
ANALYSE ANALYZE ARRAY ASYMMETRIC CURRENT_CATALOG CURRENT_ROLE DEFERRABLE DO END INITIALLY LATERAL LOCALTIME LOCALTIMESTAMP
OFFSET ONLY PLACING RETURNING SESSION_USER SOME SYMMETRIC SYSTEM_USER USER VARIADIC WINDOW AUTHORIZATION BINARY COLLATION
CONCURRENTLY CURRENT_SCHEMA FREEZE FULL ILIKE ISNULL NOTNULL OVERLAPS SIMILAR TABLESAMPLE VERBOSE`

const pgKeywords = pgReserved + `
ABORT ACTION ADD AFTER AGGREGATE ALSO ALWAYS ATTACH BACKWARD BEFORE BEGIN CACHE CALL CALLED CASCADE CASCADED CATALOG
CHAIN CHARACTERISTICS CHECKPOINT CLOSE CLUSTER COLUMNS COMMENT COMMENTS COMMIT COMMITTED CONFLICT CONNECTION CONSTRAINTS
COPY COST CSV CUBE CURRENT CURSOR CYCLE DATABASE DAY DEALLOCATE DECLARE DEFAULTS DEFERRED DEFINER DELIMITER DEPENDS DETACH
DICTIONARY DISABLE DISCARD DOMAIN EACH ENABLE ENCODING ENCRYPTED ESCAPE EVENT EXCLUDE EXCLUDING EXCLUSIVE EXECUTE EXPLAIN
EXTENSION EXTERNAL FAMILY FILTER FIRST FOLLOWING FORCE FORWARD FUNCTION FUNCTIONS GENERATED GLOBAL GRANTED GROUPS HANDLER
HEADER HOLD HOUR IDENTITY IF IMMEDIATE IMMUTABLE IMPLICIT IMPORT INCLUDE INCLUDING INCREMENT INDEX INDEXES INHERIT INHERITS
INLINE INSTEAD INVOKER ISOLATION KEY LANGUAGE LARGE LAST LEAKPROOF LEVEL LISTEN LOAD LOCAL LOCK LOCKED LOGGED MATCH MATCHED
MATERIALIZED MAXVALUE MERGE METHOD MINUTE MINVALUE MODE MONTH MOVE NEXT NO NOTHING NOTIFY NOWAIT NULLS OF OFF OIDS
OPERATOR OPTION OPTIONS ORDINALITY OTHERS OVER OVERRIDING OWNED OWNER PARALLEL PARTITION PASSWORD PLANS POLICY PRECEDING
PREPARE PREPARED PRESERVE PRIOR PRIVILEGES PROCEDURAL PROCEDURE PROCEDURES PROGRAM PUBLICATION RANGE READ REASSIGN RECHECK
RECURSIVE REFERENCING REFRESH REINDEX RELATIVE RELEASE RENAME REPEATABLE REPLACE REPLICA RESET RESTART RESTRICT RETURN
RETURNS REVOKE ROLE ROLLBACK ROLLUP ROUTINE ROUTINES ROWS RULE SAVEPOINT SCHEMA SCHEMAS SCROLL SEARCH SECOND SECURITY
SEQUENCE SEQUENCES SERIALIZABLE SERVER SESSION SETS SHARE SHOW SIMPLE SKIP SNAPSHOT SQL STABLE START STATEMENT STATISTICS
STDIN STDOUT STORAGE STORED STRICT SUBSCRIPTION SUPPORT SYSID SYSTEM TABLES TABLESPACE TEMP TEMPLATE TEMPORARY TIES
TRANSACTION TRANSFORM TRIGGER TRUNCATE TRUSTED TYPES UNBOUNDED UNCOMMITTED UNENCRYPTED UNKNOWN UNLISTEN UNLOGGED UNTIL
VACUUM VALID VALIDATE VALIDATOR VERSION VIEW VIEWS VOLATILE WITHIN WITHOUT WORK WRAPPER WRITE YEAR ZONE BETWEEN EXISTS
EXTRACT GROUPING INOUT INTERVAL NONE OUT OVERLAY POSITION ROW SETOF SUBSTRING TREAT TRIM`

const pgTypes = `SMALLINT INTEGER INT INT2 INT4 INT8 BIGINT DECIMAL NUMERIC REAL DOUBLE PRECISION FLOAT FLOAT4 FLOAT8 SERIAL BIGSERIAL
SMALLSERIAL SERIAL2 SERIAL4 SERIAL8 MONEY CHARACTER VARYING VARCHAR CHAR BPCHAR TEXT BYTEA TIMESTAMP TIMESTAMPTZ DATE TIME
TIMETZ INTERVAL BOOLEAN BOOL POINT LINE LSEG BOX PATH POLYGON CIRCLE CIDR INET MACADDR MACADDR8 BIT VARBIT TSVECTOR TSQUERY
UUID XML JSON JSONB JSONPATH INT4RANGE INT8RANGE NUMRANGE TSRANGE TSTZRANGE DATERANGE INT4MULTIRANGE INT8MULTIRANGE OID
REGCLASS REGPROC REGTYPE NAME RECORD VOID ANYELEMENT ANYARRAY CSTRING TRIGGER`

const sqliteReserved = sqlCommonReserved + `
ABORT ACTION ADD AFTER ANALYZE ATTACH AUTOINCREMENT BEFORE BEGIN CASCADE COMMIT CONFLICT DATABASE DEFERRABLE DEFERRED
DETACH DO EACH END ESCAPE EXCLUSIVE EXPLAIN FAIL GLOB IF IGNORE IMMEDIATE INDEX INDEXED INITIALLY INSTEAD ISNULL KEY
MATCH NO NOTHING NOTNULL OF OFFSET PLAN PRAGMA QUERY RAISE RECURSIVE REGEXP REINDEX RELEASE RENAME REPLACE RESTRICT
RETURNING ROLLBACK ROW ROWS SAVEPOINT TEMP TEMPORARY TRANSACTION TRIGGER VACUUM VIEW VIRTUAL WITHOUT`

const sqliteKeywords = sqliteReserved + `
ALWAYS CURRENT EXCLUDE FILTER FIRST FOLLOWING FULL GENERATED GROUPS LAST MATERIALIZED NULLS OTHERS OVER PARTITION PRECEDING
RANGE STRICT TIES UNBOUNDED WINDOW STORED`

const sqliteTypes = `INTEGER INT TINYINT SMALLINT MEDIUMINT BIGINT INT2 INT8 UNSIGNED TEXT CLOB CHARACTER VARCHAR NCHAR NVARCHAR
CHAR REAL DOUBLE FLOAT BLOB NUMERIC DECIMAL BOOLEAN DATE DATETIME ANY`

// 函数签名：一行一个，参数用逗号分隔，可选参数写成 [x]，可变参数写 ...。
const mysqlFuncs = `
COUNT(expr)
SUM(expr)
AVG(expr)
MIN(expr)
MAX(expr)
GROUP_CONCAT(expr)
BIT_AND(expr)
BIT_OR(expr)
BIT_XOR(expr)
STD(expr)
STDDEV(expr)
STDDEV_POP(expr)
STDDEV_SAMP(expr)
VAR_POP(expr)
VAR_SAMP(expr)
VARIANCE(expr)
JSON_ARRAYAGG(expr)
JSON_OBJECTAGG(key, value)
ANY_VALUE(expr)
ROW_NUMBER()
RANK()
DENSE_RANK()
PERCENT_RANK()
CUME_DIST()
NTILE(n)
LAG(expr, [n], [default])
LEAD(expr, [n], [default])
FIRST_VALUE(expr)
LAST_VALUE(expr)
NTH_VALUE(expr, n)
CONCAT(str1, str2, ...)
CONCAT_WS(separator, str1, str2, ...)
LENGTH(str)
CHAR_LENGTH(str)
CHARACTER_LENGTH(str)
BIT_LENGTH(str)
LOWER(str)
UPPER(str)
LCASE(str)
UCASE(str)
SUBSTRING(str, pos, [len])
SUBSTR(str, pos, [len])
MID(str, pos, len)
SUBSTRING_INDEX(str, delim, count)
LEFT(str, len)
RIGHT(str, len)
TRIM(str)
LTRIM(str)
RTRIM(str)
LPAD(str, len, padstr)
RPAD(str, len, padstr)
REPLACE(str, from_str, to_str)
REVERSE(str)
REPEAT(str, count)
INSTR(str, substr)
LOCATE(substr, str, [pos])
POSITION(substr IN str)
FIND_IN_SET(str, strlist)
FIELD(str, str1, str2, ...)
ELT(n, str1, str2, ...)
FORMAT(x, d, [locale])
HEX(str)
UNHEX(str)
ASCII(str)
ORD(str)
CHAR(n, ...)
SPACE(n)
STRCMP(expr1, expr2)
QUOTE(str)
INSERT(str, pos, len, newstr)
MD5(str)
SHA1(str)
SHA2(str, hash_length)
TO_BASE64(str)
FROM_BASE64(str)
REGEXP_LIKE(expr, pat, [match_type])
REGEXP_REPLACE(expr, pat, repl, [pos], [occurrence], [match_type])
REGEXP_SUBSTR(expr, pat, [pos], [occurrence], [match_type])
REGEXP_INSTR(expr, pat, [pos], [occurrence], [return_option], [match_type])
SOUNDEX(str)
BIN(n)
OCT(n)
CONV(n, from_base, to_base)
CHARSET(str)
COLLATION(str)
AES_ENCRYPT(str, key_str)
AES_DECRYPT(crypt_str, key_str)
RANDOM_BYTES(len)
UUID()
UUID_SHORT()
UUID_TO_BIN(string_uuid, [swap_flag])
BIN_TO_UUID(binary_uuid, [swap_flag])
ABS(x)
CEIL(x)
CEILING(x)
FLOOR(x)
ROUND(x, [d])
TRUNCATE(x, d)
MOD(n, m)
POW(x, y)
POWER(x, y)
SQRT(x)
EXP(x)
LN(x)
LOG(x)
LOG2(x)
LOG10(x)
SIGN(x)
PI()
RAND([seed])
GREATEST(value1, value2, ...)
LEAST(value1, value2, ...)
SIN(x)
COS(x)
TAN(x)
ASIN(x)
ACOS(x)
ATAN(x)
ATAN2(y, x)
COT(x)
DEGREES(x)
RADIANS(x)
CRC32(expr)
NOW([fsp])
CURDATE()
CURTIME([fsp])
CURRENT_DATE()
CURRENT_TIME([fsp])
CURRENT_TIMESTAMP([fsp])
SYSDATE([fsp])
UTC_DATE()
UTC_TIME([fsp])
UTC_TIMESTAMP([fsp])
LOCALTIME([fsp])
LOCALTIMESTAMP([fsp])
DATE(expr)
TIME(expr)
YEAR(date)
MONTH(date)
DAY(date)
DAYOFMONTH(date)
DAYOFWEEK(date)
DAYOFYEAR(date)
WEEKDAY(date)
WEEK(date, [mode])
YEARWEEK(date, [mode])
QUARTER(date)
HOUR(time)
MINUTE(time)
SECOND(time)
MICROSECOND(expr)
DAYNAME(date)
MONTHNAME(date)
LAST_DAY(date)
DATE_ADD(date, INTERVAL expr unit)
DATE_SUB(date, INTERVAL expr unit)
ADDDATE(date, days)
SUBDATE(date, days)
ADDTIME(expr1, expr2)
SUBTIME(expr1, expr2)
DATEDIFF(expr1, expr2)
TIMEDIFF(expr1, expr2)
TIMESTAMPDIFF(unit, datetime_expr1, datetime_expr2)
TIMESTAMPADD(unit, interval, datetime_expr)
DATE_FORMAT(date, format)
TIME_FORMAT(time, format)
STR_TO_DATE(str, format)
FROM_UNIXTIME(unix_timestamp, [format])
UNIX_TIMESTAMP([date])
FROM_DAYS(n)
TO_DAYS(date)
TO_SECONDS(expr)
SEC_TO_TIME(seconds)
TIME_TO_SEC(time)
MAKEDATE(year, dayofyear)
MAKETIME(hour, minute, second)
EXTRACT(unit FROM date)
CONVERT_TZ(dt, from_tz, to_tz)
PERIOD_ADD(p, n)
PERIOD_DIFF(p1, p2)
IF(expr1, expr2, expr3)
IFNULL(expr1, expr2)
NULLIF(expr1, expr2)
COALESCE(value, ...)
ISNULL(expr)
CAST(expr AS type)
CONVERT(expr, type)
JSON_EXTRACT(json_doc, path, ...)
JSON_UNQUOTE(json_val)
JSON_OBJECT(key, val, ...)
JSON_ARRAY(val, ...)
JSON_CONTAINS(target, candidate, [path])
JSON_CONTAINS_PATH(json_doc, one_or_all, path, ...)
JSON_KEYS(json_doc, [path])
JSON_LENGTH(json_doc, [path])
JSON_SET(json_doc, path, val, ...)
JSON_INSERT(json_doc, path, val, ...)
JSON_REPLACE(json_doc, path, val, ...)
JSON_REMOVE(json_doc, path, ...)
JSON_TYPE(json_val)
JSON_VALID(val)
JSON_SEARCH(json_doc, one_or_all, search_str, ...)
JSON_MERGE_PATCH(json_doc, json_doc, ...)
JSON_MERGE_PRESERVE(json_doc, json_doc, ...)
JSON_PRETTY(json_val)
JSON_QUOTE(string)
JSON_DEPTH(json_doc)
JSON_ARRAY_APPEND(json_doc, path, val, ...)
JSON_ARRAY_INSERT(json_doc, path, val, ...)
JSON_VALUE(json_doc, path)
JSON_OVERLAPS(json_doc1, json_doc2)
JSON_SCHEMA_VALID(schema, document)
DATABASE()
SCHEMA()
USER()
CURRENT_USER()
SESSION_USER()
SYSTEM_USER()
VERSION()
CONNECTION_ID()
LAST_INSERT_ID([expr])
ROW_COUNT()
FOUND_ROWS()
BENCHMARK(count, expr)
SLEEP(duration)
GET_LOCK(str, timeout)
RELEASE_LOCK(str)
IS_FREE_LOCK(str)
INET_ATON(expr)
INET_NTOA(expr)
INET6_ATON(expr)
INET6_NTOA(expr)
ST_GEOMFROMTEXT(wkt, [srid])
ST_ASTEXT(g)
ST_DISTANCE(g1, g2)
ST_CONTAINS(g1, g2)
ST_X(p)
ST_Y(p)
POINT(x, y)
DEFAULT(col)
VALUES(col)
GROUPING(expr, ...)
`

const pgFuncs = `
count(expr)
sum(expr)
avg(expr)
min(expr)
max(expr)
string_agg(expression, delimiter)
array_agg(expression)
json_agg(expression)
jsonb_agg(expression)
json_object_agg(name, value)
jsonb_object_agg(name, value)
bool_and(expr)
bool_or(expr)
every(expr)
bit_and(expr)
bit_or(expr)
stddev(expr)
stddev_pop(expr)
stddev_samp(expr)
variance(expr)
var_pop(expr)
var_samp(expr)
corr(y, x)
covar_pop(y, x)
covar_samp(y, x)
regr_slope(y, x)
percentile_cont(fraction)
percentile_disc(fraction)
mode()
row_number()
rank()
dense_rank()
percent_rank()
cume_dist()
ntile(num_buckets)
lag(value, [offset], [default])
lead(value, [offset], [default])
first_value(value)
last_value(value)
nth_value(value, n)
length(string)
char_length(string)
character_length(string)
octet_length(string)
bit_length(string)
lower(string)
upper(string)
initcap(string)
substring(string, start, [count])
substr(string, start, [count])
position(substring IN string)
strpos(string, substring)
left(string, n)
right(string, n)
trim(string)
ltrim(string, [characters])
rtrim(string, [characters])
btrim(string, [characters])
lpad(string, length, [fill])
rpad(string, length, [fill])
replace(string, from, to)
translate(string, from, to)
reverse(string)
repeat(string, number)
concat(val1, val2, ...)
concat_ws(sep, val1, val2, ...)
format(formatstr, formatarg, ...)
split_part(string, delimiter, n)
string_to_array(string, delimiter, [null_string])
array_to_string(array, delimiter, [null_string])
regexp_replace(source, pattern, replacement, [flags])
regexp_match(string, pattern, [flags])
regexp_matches(string, pattern, [flags])
regexp_split_to_array(string, pattern, [flags])
regexp_split_to_table(string, pattern, [flags])
regexp_like(string, pattern, [flags])
regexp_count(string, pattern, [start], [flags])
starts_with(string, prefix)
md5(string)
sha256(bytea)
encode(bytes, format)
decode(string, format)
to_hex(integer)
ascii(string)
chr(integer)
quote_ident(string)
quote_literal(string)
quote_nullable(value)
convert_from(bytes, src_encoding)
convert_to(string, dest_encoding)
gen_random_uuid()
abs(x)
ceil(x)
ceiling(x)
floor(x)
round(x, [s])
trunc(x, [s])
mod(y, x)
power(a, b)
sqrt(x)
cbrt(x)
exp(x)
ln(x)
log(x)
log10(x)
sign(x)
pi()
random()
setseed(seed)
greatest(value, ...)
least(value, ...)
div(y, x)
degrees(x)
radians(x)
sin(x)
cos(x)
tan(x)
atan2(y, x)
width_bucket(operand, low, high, count)
gcd(a, b)
lcm(a, b)
factorial(n)
now()
clock_timestamp()
statement_timestamp()
transaction_timestamp()
timeofday()
date_trunc(field, source, [time_zone])
date_part(field, source)
extract(field FROM source)
age(timestamp, [timestamp])
make_date(year, month, day)
make_time(hour, min, sec)
make_timestamp(year, month, day, hour, min, sec)
make_timestamptz(year, month, day, hour, min, sec, [timezone])
make_interval([years], [months], [weeks], [days], [hours], [mins], [secs])
to_char(value, format)
to_date(text, format)
to_timestamp(text, format)
to_number(text, format)
date_bin(stride, source, origin)
justify_days(interval)
justify_hours(interval)
justify_interval(interval)
isfinite(value)
generate_series(start, stop, [step])
coalesce(value, ...)
nullif(value1, value2)
to_json(anyelement)
to_jsonb(anyelement)
json_build_object(key, value, ...)
jsonb_build_object(key, value, ...)
json_build_array(value, ...)
jsonb_build_array(value, ...)
json_object(keys, values)
jsonb_set(target, path, new_value, [create_if_missing])
jsonb_insert(target, path, new_value, [insert_after])
jsonb_pretty(jsonb)
json_typeof(json)
jsonb_typeof(jsonb)
json_array_length(json)
jsonb_array_length(jsonb)
json_each(json)
jsonb_each(jsonb)
json_each_text(json)
jsonb_each_text(jsonb)
json_object_keys(json)
jsonb_object_keys(jsonb)
json_extract_path(from_json, path_elems, ...)
jsonb_extract_path(from_json, path_elems, ...)
json_extract_path_text(from_json, path_elems, ...)
jsonb_extract_path_text(from_json, path_elems, ...)
json_array_elements(json)
jsonb_array_elements(jsonb)
json_array_elements_text(json)
jsonb_array_elements_text(jsonb)
jsonb_strip_nulls(jsonb)
jsonb_path_query(target, path, [vars], [silent])
jsonb_path_exists(target, path, [vars], [silent])
row_to_json(record, [pretty])
json_populate_record(base, from_json)
jsonb_populate_record(base, from_json)
jsonb_to_record(from_json)
array_length(array, dimension)
array_append(array, element)
array_prepend(element, array)
array_cat(array1, array2)
array_remove(array, element)
array_replace(array, from, to)
array_position(array, element, [start])
array_positions(array, element)
unnest(array, ...)
cardinality(array)
array_dims(array)
array_lower(array, dimension)
array_upper(array, dimension)
array_fill(value, dimensions)
array_ndims(array)
version()
current_database()
current_schema()
current_schemas(include_implicit)
pg_backend_pid()
pg_cancel_backend(pid)
pg_terminate_backend(pid, [timeout])
pg_size_pretty(size)
pg_total_relation_size(relation)
pg_relation_size(relation, [fork])
pg_table_size(relation)
pg_indexes_size(relation)
pg_database_size(name)
pg_column_size(value)
pg_typeof(value)
has_table_privilege(user, table, privilege)
pg_get_viewdef(view)
pg_get_indexdef(index_oid)
pg_get_constraintdef(constraint_oid)
pg_get_functiondef(func_oid)
pg_get_serial_sequence(table, column)
nextval(regclass)
currval(regclass)
setval(regclass, value, [is_called])
lastval()
txid_current()
pg_current_wal_lsn()
pg_is_in_recovery()
pg_sleep(seconds)
obj_description(oid, catalog)
col_description(table_oid, column_number)
format_type(type_oid, typemod)
to_regclass(text)
pg_advisory_lock(key)
pg_try_advisory_lock(key)
pg_advisory_unlock(key)
set_config(setting_name, new_value, is_local)
current_setting(setting_name, [missing_ok])
inet_client_addr()
host(inet)
masklen(inet)
network(inet)
to_tsvector([config], document)
to_tsquery([config], query)
plainto_tsquery([config], query)
websearch_to_tsquery([config], query)
phraseto_tsquery([config], query)
ts_rank(vector, query)
ts_headline([config], document, query, [options])
setweight(vector, weight)
`

const sqliteFuncs = `
abs(X)
changes()
char(X1, X2, ...)
coalesce(X, Y, ...)
concat(X, ...)
concat_ws(SEP, X, ...)
format(FORMAT, ...)
glob(X, Y)
hex(X)
ifnull(X, Y)
iif(X, Y, Z)
instr(X, Y)
last_insert_rowid()
length(X)
like(X, Y, [Z])
likelihood(X, Y)
likely(X)
lower(X)
ltrim(X, [Y])
max(X, ...)
min(X, ...)
nullif(X, Y)
octet_length(X)
printf(FORMAT, ...)
quote(X)
random()
randomblob(N)
replace(X, Y, Z)
round(X, [Y])
rtrim(X, [Y])
sign(X)
soundex(X)
sqlite_version()
substr(X, Y, [Z])
substring(X, Y, [Z])
total_changes()
trim(X, [Y])
typeof(X)
unhex(X, [Y])
unicode(X)
unlikely(X)
upper(X)
zeroblob(N)
avg(X)
count(X)
group_concat(X, [Y])
string_agg(X, Y)
sum(X)
total(X)
date(time_value, modifier, ...)
time(time_value, modifier, ...)
datetime(time_value, modifier, ...)
julianday(time_value, modifier, ...)
unixepoch(time_value, modifier, ...)
strftime(format, time_value, modifier, ...)
timediff(time_value, time_value)
json(json)
json_array(value, ...)
json_array_length(json, [path])
json_extract(json, path, ...)
json_insert(json, path, value, ...)
json_object(label, value, ...)
json_patch(json1, json2)
json_remove(json, path, ...)
json_replace(json, path, value, ...)
json_set(json, path, value, ...)
json_type(json, [path])
json_valid(json)
json_quote(value)
json_group_array(value)
json_group_object(name, value)
json_each(json, [path])
json_tree(json, [path])
row_number()
rank()
dense_rank()
percent_rank()
cume_dist()
ntile(N)
lag(expr, [offset], [default])
lead(expr, [offset], [default])
first_value(expr)
last_value(expr)
nth_value(expr, N)
acos(X)
asin(X)
atan(X)
atan2(Y, X)
ceil(X)
ceiling(X)
cos(X)
degrees(X)
exp(X)
floor(X)
ln(X)
log(X)
log10(X)
log2(X)
mod(X, Y)
pi()
pow(X, Y)
power(X, Y)
radians(X)
sin(X)
sqrt(X)
tan(X)
trunc(X)
`

// fnSig 是函数签名。
type fnSig struct {
	Name   string
	Params []string
}

func (f fnSig) label() string { return f.Name + "(" + strings.Join(f.Params, ", ") + ")" }

// sqlWords 是一个方言的词表。
type sqlWords struct {
	reserved map[string]bool
	keywords map[string]bool
	types    map[string]bool
	funcs    map[string]fnSig // 键为大写函数名
	kwList   []string         // 补全用（大写，已排序）
	typeList []string
	fnList   []fnSig
}

func wordSet(lists ...string) map[string]bool {
	m := map[string]bool{}
	for _, l := range lists {
		for _, w := range strings.Fields(l) {
			m[strings.ToUpper(w)] = true
		}
	}
	return m
}

func parseFuncs(s string) (map[string]fnSig, []fnSig) {
	m := map[string]fnSig{}
	var list []fnSig
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		i := strings.IndexByte(line, '(')
		if line == "" || i <= 0 || !strings.HasSuffix(line, ")") {
			continue
		}
		f := fnSig{Name: line[:i], Params: []string{}}
		inner := strings.TrimSpace(line[i+1 : len(line)-1])
		if inner != "" {
			for _, p := range strings.Split(inner, ",") {
				f.Params = append(f.Params, strings.TrimSpace(p))
			}
		}
		key := strings.ToUpper(f.Name)
		if _, dup := m[key]; dup {
			continue
		}
		m[key] = f
		list = append(list, f)
	}
	return m, list
}

func setList(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var (
	wordsOnce  sync.Once
	wordTables [3]*sqlWords
)

func words(d dialect) *sqlWords {
	wordsOnce.Do(func() {
		build := func(reserved, keywords, types, funcs string) *sqlWords {
			w := &sqlWords{reserved: wordSet(reserved), keywords: wordSet(keywords), types: wordSet(types)}
			w.funcs, w.fnList = parseFuncs(funcs)
			kw := map[string]bool{}
			for k := range w.keywords {
				if !w.types[k] {
					kw[k] = true
				}
			}
			w.kwList = setList(kw)
			w.typeList = setList(w.types)
			return w
		}
		wordTables[dMySQL] = build(mysqlReserved, mysqlKeywords, mysqlTypes, mysqlFuncs)
		wordTables[dPostgres] = build(pgReserved, pgKeywords, pgTypes, pgFuncs)
		wordTables[dSQLite] = build(sqliteReserved, sqliteKeywords, sqliteTypes, sqliteFuncs)
	})
	return wordTables[d]
}

// structuralKW 是后面跟 ( 时仍按关键字着色的词（不是函数调用）。
var structuralKW = wordSet(`VALUES IN EXISTS ON USING AS KEY INDEX TABLE INTO PRIMARY UNIQUE CHECK REFERENCES FOREIGN OVER
FILTER WITHIN AND OR NOT ALL ANY SOME SELECT WHERE FROM JOIN WHEN THEN ELSE RETURNS PARTITION BY WITH AGAINST LATERAL
RECURSIVE CONSTRAINT DEFAULT COLUMNS EXCEPT UNION INTERSECT ARRAY ROW DISTINCT`)

// tableIntro 是后面跟表名（或别名）的关键字：它们后面的词按标识符处理。
var tableIntro = wordSet(`FROM JOIN UPDATE INTO TABLE VIEW REFERENCES DATABASE SCHEMA USE DESCRIBE TRUNCATE AS STRAIGHT_JOIN
TABLES EXISTS SEQUENCE TYPE INDEX TRIGGER PROCEDURE FUNCTION EVENT DOMAIN EXTENSION COLLATION ROLE USER LIKE`)
