package driver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/herubber/dbstudio/internal/core"
)

// BuildTLSConfig 统一构造全驱动复用的纯 Go TLS 配置（零 OpenSSL 依赖）
func BuildTLSConfig(cfg *core.SSLConfig, serverName string) (*tls.Config, error) {
	if cfg == nil || cfg.Mode == "" || cfg.Mode == core.SSLDisable {
		return nil, nil
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
	}

	switch cfg.Mode {
	case core.SSLPrefer, core.SSLRequire:
		// 仅加密链路，不强制校验证书链（内网自签证书高频场景）
		tlsCfg.InsecureSkipVerify = true
	case core.SSLVerifyCA:
		// 校验证书链合法性，但允许主机名不匹配（如通过 IP/SSH 隧道访问）
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyCertChainOnly(rawCerts, tlsCfg.RootCAs)
		}
	case core.SSLVerifyFull:
		tlsCfg.InsecureSkipVerify = false
	default:
		return nil, core.NewError(core.CodeBadRequest, "不支持的 SSL 模式: "+string(cfg.Mode), nil)
	}

	if strings.TrimSpace(cfg.CA) != "" {
		caPEM, err := loadPEMOrFile(cfg.CA)
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "加载 SSL CA 证书失败", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, core.NewError(core.CodeBadRequest, "解析 SSL CA PEM 内容失败", nil)
		}
		tlsCfg.RootCAs = pool
	}

	if strings.TrimSpace(cfg.ClientCert) != "" || strings.TrimSpace(cfg.ClientKey) != "" {
		certPEM, err := loadPEMOrFile(cfg.ClientCert)
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "加载客户端证书失败", err)
		}
		keyPEM, err := loadPEMOrFile(cfg.ClientKey)
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "加载客户端私钥失败", err)
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "客户端证书与私钥不匹配", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

func verifyCertChainOnly(rawCerts [][]byte, roots *x509.CertPool) error {
	if len(rawCerts) == 0 {
		return fmt.Errorf("服务端未提供 TLS 证书")
	}
	certs := make([]*x509.Certificate, len(rawCerts))
	for i, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("解析证书失败: %w", err)
		}
		certs[i] = c
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
	})
	return err
}

// loadPEMOrFile 兼容直接粘贴 PEM 文本与填写本机文件路径两种输入形态
func loadPEMOrFile(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "-----BEGIN ") {
		return []byte(trimmed), nil
	}
	return os.ReadFile(trimmed)
}

// SSHTunnel 进程内纯 Go SSH 隧道（直接作为各数据库驱动的 DialContext，零子进程、零临时密钥文件）
type SSHTunnel struct {
	client *ssh.Client
}

// OpenSSHTunnel 按配置建立 SSH 连接；未启用时返回 (nil, nil)
func OpenSSHTunnel(ctx context.Context, cfg *core.SSHConfig) (*SSHTunnel, error) {
	if cfg == nil || !cfg.Enabled {
		return nil, nil
	}
	host := strings.TrimSpace(cfg.Host)
	user := strings.TrimSpace(cfg.Username)
	if host == "" {
		return nil, core.NewError(core.CodeBadRequest, "SSH 隧道缺少跳板机主机地址", nil)
	}
	if user == "" {
		return nil, core.NewError(core.CodeBadRequest, "SSH 隧道缺少登录用户名", nil)
	}
	port := cfg.Port
	if port <= 0 {
		port = 22
	}

	authMethods, err := buildSSHAuthMethods(cfg)
	if err != nil {
		return nil, err
	}

	sshCfg := &ssh.ClientConfig{
		User: user,
		Auth: authMethods,
		// 工具类内网环境跳板机通常无固定 known_hosts；后续可扩展指纹固定校验
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var d net.Dialer
	rawConn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, fmt.Sprintf("连接 SSH 跳板机 %s 失败", addr), err)
	}

	// 将 ctx 截止时间应用到 SSH 握手阶段
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	}
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, sshCfg)
	if err != nil {
		_ = rawConn.Close()
		dbErr := core.NewError(core.CodeConnFailed, fmt.Sprintf("SSH 握手认证失败 (%s@%s)", user, addr), err)
		dbErr.Detail = err.Error()
		return nil, dbErr
	}
	_ = rawConn.SetDeadline(time.Time{})
	return &SSHTunnel{client: ssh.NewClient(c, chans, reqs)}, nil
}

func buildSSHAuthMethods(cfg *core.SSHConfig) ([]ssh.AuthMethod, error) {
	switch cfg.Auth {
	case core.SSHAuthPassword:
		if cfg.Secret == "" {
			return nil, core.NewError(core.CodeBadRequest, "SSH 密码认证缺少密码", nil)
		}
		secret := cfg.Secret
		// 同时支持 password 与 keyboard-interactive，兼容天翼云/欧拉/RHEL 等启用 PAM 交互认证的跳板机
		return []ssh.AuthMethod{
			ssh.Password(secret),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = secret
				}
				return answers, nil
			}),
		}, nil

	case core.SSHAuthKey:
		if strings.TrimSpace(cfg.Secret) == "" {
			return nil, core.NewError(core.CodeBadRequest, "SSH 私钥认证缺少私钥内容或路径", nil)
		}
		keyBytes, err := loadPEMOrFile(cfg.Secret)
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "读取 SSH 私钥失败", err)
		}
		var signer ssh.Signer
		if cfg.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(cfg.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(keyBytes)
		}
		if err != nil {
			return nil, core.NewError(core.CodeBadRequest, "解析 SSH 私钥失败（如私钥有口令请填写 passphrase）", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil

	default:
		return nil, core.NewError(core.CodeBadRequest, "不支持的 SSH 认证方式: "+string(cfg.Auth), nil)
	}
}

// DialContext 通过已建立的 SSH 通道直连目标内网数据库地址（实现 mssql.Dialer 与通用 DialContext 签名）
func (t *SSHTunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return t.client.DialContext(ctx, network, addr)
}

// StartLocalForward 为不支持自定义 DialContext 的纯 Go 驱动（如 Oracle / DM8）在 127.0.0.1 开一个仅限进程内使用的临时转发端口
func (t *SSHTunnel) StartLocalForward(remoteAddr string) (localHost string, localPort int, closeFn func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", 0, nil, core.NewError(core.CodeInternal, "启动本地 SSH 转发监听失败", err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)

	go func() {
		for {
			localConn, lErr := ln.Accept()
			if lErr != nil {
				return
			}
			go func(lc net.Conn) {
				defer func() { _ = lc.Close() }()
				rc, dErr := t.client.Dial("tcp", remoteAddr)
				if dErr != nil {
					return
				}
				defer func() { _ = rc.Close() }()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(rc, lc); done <- struct{}{} }()
				go func() { _, _ = io.Copy(lc, rc); done <- struct{}{} }()
				<-done
			}(localConn)
		}
	}()

	return "127.0.0.1", tcpAddr.Port, func() { _ = ln.Close() }, nil
}

// Close 关闭底层 SSH 隧道连接
func (t *SSHTunnel) Close() error {
	if t == nil || t.client == nil {
		return nil
	}
	return t.client.Close()
}
