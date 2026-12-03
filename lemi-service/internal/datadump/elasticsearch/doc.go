// Package elasticsearch 是 Elasticsearch / OpenSearch 的自研导出导入器与备份方式 lemi（docs/drivers/elasticsearch.md §11）：
// 每个索引与数据流用 PIT + search_after 一致读取，连同映射、设置、别名、模板打成 tar 包 .lemies；导入用 _bulk；
// 还原校验在校验连接上还原成 lemi_verify_<随机>_<索引> 后比对文档数与内容哈希，结束时删除。
//
// 只通过 esapi.Requester 访问服务器（驱动的连接实现它），不导入驱动包：驱动包空导入本包来注册备份方式。
package elasticsearch
