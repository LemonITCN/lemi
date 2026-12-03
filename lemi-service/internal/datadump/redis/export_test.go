package redis

import "context"

// KeyDigestsForTest 逐键摘要（只给测试用）：内容不一致时找出是哪些键。
func KeyDigestsForTest(ctx context.Context, ks Keyspace, db int) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := newKeyScanner().each(ctx, ks, db, func(batch []keyItem) error {
		for _, it := range batch {
			out[string(it.Key)] = KeyDigest(it.Dump, it.JSON, it.TTL > 0)
		}
		return nil
	})
	return out, err
}
