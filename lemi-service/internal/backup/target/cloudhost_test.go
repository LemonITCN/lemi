package target

import "testing"

func TestCloudStorageHost(t *testing.T) {
	// cosOptionsFrom / ossEndpointFrom 拼出来的官方端点都要能匹配
	o, err := cosOptionsFrom(COSConfig{Region: "ap-beijing", Bucket: "lemon-cloud-backup-1255447022", SecretID: "id", SecretKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	official := []string{o.endpoint, o.bucket + "." + o.endpoint}
	for _, internal := range []bool{false, true} {
		_, h, err := ossEndpointFrom(OSSConfig{Region: "cn-hangzhou", Bucket: "my-backup", Internal: internal})
		if err != nil {
			t.Fatal(err)
		}
		official = append(official, h)
	}
	official = append(official, "oss-cn-hangzhou-internal.aliyuncs.com")
	for _, h := range official {
		if !CloudStorageHost(h) {
			t.Errorf("%s 应当是官方端点", h)
		}
	}
	// 同后缀下的其他服务、拼接伪造、换后缀都不算
	for _, h := range []string{
		"alb-abc123.cn-hangzhou.alb.aliyuncs.com",
		"my-backup.alb-abc.cn-hangzhou.alb.aliyuncs.com",
		"lb-abc.clb.myqcloud.com",
		"x.y.cos.ap-beijing.myqcloud.com",
		"backup.cos.ap-beijing.myqcloud.com", // COS 存储桶必须带 -APPID
		"backup-1250000000.cos-website.ap-beijing.myqcloud.com",
		"cos.ap-beijing.myqcloud.com.evil.com",
		"oss-cn-hangzhou.aliyuncs.com.evil.com",
		"evil.com",
		"169.254.0.49",
		"",
	} {
		if CloudStorageHost(h) {
			t.Errorf("%s 不应当是官方端点", h)
		}
	}
}
