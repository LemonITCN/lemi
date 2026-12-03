// MongoDB 自测的种子数据（samples/*.json 就是对这份数据经 Lemi 接口读出的原文）。
// 只在开发核对时用：起一个不认证的 MongoDB 7 后执行
//   docker cp seed.mongosh.js lemi-gtk-mongo:/tmp/seed.js && docker exec lemi-gtk-mongo mongosh --quiet /tmp/seed.js
// 再用 LEMI_SELFTEST_MONGO=host.docker.internal:<端口> ONLY=mongodb 跑自测，连库的部分会把原文另存为 live-*.json。
const shop = db.getSiblingDB("shop");
shop.dropDatabase();

let seed = 20261203;
function rnd() {
  seed = (seed * 1103515245 + 12345) % 2147483648;
  return seed / 2147483648;
}
function pick(a) { return a[Math.floor(rnd() * a.length)]; }

const cities = ["上海", "北京", "杭州", "深圳", "成都", "南京", "武汉"];
const statuses = ["new", "paid", "paid", "paid", "shipped", "done"];
const skus = ["A-1", "A-2", "B-7", "C-3", "D-9", "E-4"];
const now = Date.now();

// orders：校验规则（moderate / warn），1200 篇文档
shop.createCollection("orders", {
  validator: {
    $jsonSchema: {
      bsonType: "object",
      required: ["user", "status", "total"],
      properties: {
        user: { bsonType: "string", description: "下单用户" },
        status: { enum: ["new", "paid", "shipped", "done", null] },
        total: { bsonType: ["decimal", "double"], minimum: 0 },
        items: { bsonType: "array", items: { bsonType: "object", required: ["sku", "qty"] } }
      }
    }
  },
  validationLevel: "moderate",
  validationAction: "warn"
});
const docs = [];
for (let i = 0; i < 1199; i++) {
  const n = 1 + Math.floor(rnd() * 3);
  const items = [];
  for (let k = 0; k < n; k++) items.push({ sku: pick(skus), qty: NumberInt(1 + Math.floor(rnd() * 4)), price: Math.round(rnd() * 9000) / 100 + 0.5 });
  const d = {
    _id: ObjectId(),
    user: "u-" + (10000 + Math.floor(rnd() * 900)),
    status: rnd() < 0.03 ? null : pick(statuses),
    total: rnd() < 0.82 ? NumberDecimal((Math.round(rnd() * 50000) / 100).toFixed(2)) : Math.round(rnd() * 50000) / 100 + 0.25,
    items: items
  };
  if (rnd() < 0.64) d.address = { city: pick(cities), zip: String(100000 + Math.floor(rnd() * 800000)), tags: rnd() < 0.5 ? ["home", "default"] : ["office"] };
  d.created = new Date(now - Math.floor(rnd() * 25 * 86400000));
  d.views = NumberLong("90071992547" + String(40993 + i));
  if (i % 3 === 0) d.email = "user" + i + "@example.com";
  d.flags = null;
  d.vip = rnd() < 0.2;
  docs.push(d);
}
shop.orders.insertMany(docs);
// 文档编辑器的样例：固定 _id；最后一个字段名像整数（"2023"），用 $set 追加在末尾（JS 对象会把它挪到最前面）
const id = ObjectId("65a1b2c3d4e5f60718293a4b");
shop.orders.insertOne({
  _id: id,
  user: "u-10293",
  status: "paid",
  total: NumberDecimal("128.50"),
  items: [{ sku: "A-1", qty: NumberInt(2), price: 19.9 }, { sku: "B-7", qty: NumberInt(1), price: Double(89.0) }],
  address: { city: "上海", zip: "200000", tags: ["home", "default"] },
  created: new Date(now - 3 * 86400000),
  views: NumberLong("9007199254740993"),
  email: "zhang.wei@example.com",
  flags: null,
  vip: true
});
shop.orders.updateOne({ _id: id }, { $set: { "2023": { orders: NumberInt(14), refunds: NumberInt(1) } } });
// 索引：复合索引的键名按字母排好序（status < total），TTL、部分 + 隐藏、唯一 + 稀疏 + 排序规则
shop.orders.createIndex({ status: 1, total: -1 }, { name: "status_1_total_-1" });
shop.orders.createIndex({ created: 1 }, { name: "created_ttl", expireAfterSeconds: 7776000 });
shop.orders.createIndex({ status: 1 }, { name: "status_paid", partialFilterExpression: { status: { $eq: "paid" } }, hidden: true });
shop.orders.createIndex({ email: 1 }, { name: "email_zh", unique: true, sparse: true, collation: { locale: "zh", strength: 2 } });

// audit_log：固定集合，带排序规则与变更流前后镜像
shop.createCollection("audit_log", { capped: true, size: 104857600, max: 500000, collation: { locale: "zh", strength: 2 }, changeStreamPreAndPostImages: { enabled: true } });
for (let i = 0; i < 40; i++) shop.audit_log.insertOne({ at: new Date(now - i * 60000), actor: "admin", action: pick(["login", "export", "update"]), ok: true });

// sessions：键名不按字母顺序的复合索引（user > created），核对「发送时键顺序保不住就不发」
for (let i = 0; i < 30; i++) shop.sessions.insertOne({ user: "u-" + (10000 + i), created: new Date(now - i * 3600000), ip: "10.0.0." + i });
shop.sessions.createIndex({ user: 1, created: -1 }, { name: "user_1_created_-1" });

// metrics：时序集合；order_summary：视图
shop.createCollection("metrics", { timeseries: { timeField: "ts", metaField: "meta", granularity: "minutes" }, expireAfterSeconds: 2592000 });
for (let i = 0; i < 60; i++) shop.metrics.insertOne({ ts: new Date(now - i * 60000), meta: { host: "web-" + (i % 3) }, cpu: Math.round(rnd() * 1000) / 10, mem: NumberLong(String(1000000 + i)) });
shop.createView("order_summary", "orders", [{ $group: { _id: "$status", orders: { $sum: 1 } } }]);
print("seeded", shop.orders.countDocuments(), shop.getCollectionNames());
