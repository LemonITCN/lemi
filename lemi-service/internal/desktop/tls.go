package desktop

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"strings"
)

// 远程服务器的 TLS（docs/desktop.md §4.4）：
//   - 没有固定指纹：按系统信任链与主机名校验（公网 CA 签发的证书，例如 Let's Encrypt，正常轮换不受影响）；
//   - 系统不信任（自签名、内网 CA）：报 tls_untrusted 并附证书信息，用户确认后 servers.trust 把这张证书的指纹固定下来；
//   - 固定了指纹：只认这一张证书（不再看系统信任链与主机名），证书一变就拒绝并报 tls_untrusted（extra.changed = true）。
// 指纹是证书 DER 的 SHA-256，写成 "SHA256:<base64 无填充>"（与 SSH 主机指纹同一写法）。

// TLSUntrustedError 证书不受信或与固定的指纹不同。
type TLSUntrustedError struct {
	Fingerprint string // 服务器这次出示的证书指纹
	Subject     string
	Issuer      string
	NotAfter    int64 // Unix 毫秒
	Pinned      string
	Reason      T // 不受信的原因（extra.reason 按界面语言给出）
}

func (e *TLSUntrustedError) Error() string { return e.message().In(langZH) }

func (e *TLSUntrustedError) message() T {
	if e.Pinned != "" {
		return Tf("服务器证书与之前确认过的不同（可能被中间人替换，也可能是服务器换了证书）")
	}
	return Tf("服务器证书不受信任：%v", e.Reason)
}

func (e *TLSUntrustedError) rpcError() *Error {
	extra := map[string]any{"fingerprint": e.Fingerprint, "subject": e.Subject, "issuer": e.Issuer, "not_after": e.NotAfter,
		"reason": e.Reason, "changed": e.Pinned != ""}
	if e.Pinned != "" {
		extra["pinned"] = e.Pinned
	}
	err := errT(CodeTLSUntrusted, e.message())
	err.Extra = extra
	return err
}

// CertFingerprint 证书指纹。
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func untrusted(leaf *x509.Certificate, pinned string, reason T) *TLSUntrustedError {
	return &TLSUntrustedError{Fingerprint: CertFingerprint(leaf.Raw), Subject: leaf.Subject.String(), Issuer: leaf.Issuer.String(),
		NotAfter: leaf.NotAfter.UnixMilli(), Pinned: pinned, Reason: reason}
}

// tlsConfig 远程服务器的 TLS 配置；pin 返回当前固定的指纹（没有为空）。
func tlsConfig(host string, pin func() string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// 证书校验在 VerifyConnection 里自己做（系统信任链 + 主机名，或者与固定的指纹完全相同），
		// 标准校验关掉是为了在不受信时拿到证书信息给用户确认，而不是跳过校验。
		InsecureSkipVerify: true, //nolint:gosec
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return &TLSUntrustedError{Reason: Tf("服务器没有提供证书")}
			}
			leaf := cs.PeerCertificates[0]
			if p := pin(); p != "" {
				if subtle.ConstantTimeCompare([]byte(CertFingerprint(leaf.Raw)), []byte(p)) == 1 {
					return nil
				}
				return untrusted(leaf, p, Tf("证书指纹与固定的不同"))
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter}); err != nil {
				return untrusted(leaf, "", certReason(err))
			}
			return nil
		},
	}
}

func certReason(err error) T {
	switch e := err.(type) {
	case x509.UnknownAuthorityError:
		return Tf("签发者不受信任（自签名或内网 CA）")
	case x509.HostnameError:
		return Tf("证书与服务器地址不符（%s）", e.Error())
	case x509.CertificateInvalidError:
		if e.Reason == x509.Expired {
			return Tf("证书已过期或尚未生效")
		}
	}
	s := err.Error()
	if strings.Contains(s, "certificate signed by unknown authority") || strings.Contains(s, "not trusted") {
		return Tf("签发者不受信任（自签名或内网 CA）")
	}
	return Tf("证书校验失败（%s）", s)
}
