package backup

import (
	"context"
	"crypto/md5" // S3 的 Content-MD5 字段，完整性复核使用 SHA-256。
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

// 密钥只从 Dashboard 主机上的独立文件读取。配置、SDK 原始错误和上游响应均不传给管理接口。
type s3Config struct {
	Endpoint  string `json:"endpoint"`
	Bucket    string `json:"bucket"`
	Region    string `json:"region"`
	Prefix    string `json:"prefix"`
	PathStyle bool   `json:"path_style"`
	CAFile    string `json:"ca_file"`
	AllowHTTP bool   `json:"allow_private_http"`
	AccessKey string `json:"access_key_id"`
	SecretKey string `json:"secret_access_key"`
	Token     string `json:"session_token"`
	PartMiB   int64  `json:"part_size_mib"`
	Timeout   int    `json:"timeout_seconds"`
}
type objectStore struct {
	client                 *s3.Client
	transport              *http.Transport
	bucket, prefix, target string
	part                   int64
	timeout                time.Duration
}

var errS3Config = errors.New("invalid or unreadable S3 configuration")
var errUpload = errors.New("S3 upload failed")
var errVerify = errors.New("S3 readback verification failed")
var bucketRE = regexp.MustCompile("^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$")
var regionRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9-]{0,62}$")

// ValidateS3Config 仅校验本机配置和凭据文件，不访问对象存储。
func ValidateS3Config(path string) error {
	store, err := loadStore(path)
	if err != nil {
		return err
	}
	store.close()
	return nil
}

func loadStore(path string) (*objectStore, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 64<<10 {
		return nil, errS3Config
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errS3Config
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) || actual.Mode().Perm()&0077 != 0 {
		return nil, errS3Config
	}
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	cfg := s3Config{PathStyle: true, PartMiB: 64, Timeout: 3600}
	if err != nil || len(b) > 64<<10 || httpx.DecodeStrictJSON(b, &cfg) != nil {
		return nil, errS3Config
	}
	return cfg.open()
}
func (c s3Config) open() (*objectStore, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errS3Config
	}
	if u.Scheme != "https" {
		addr, e := netip.ParseAddr(u.Hostname())
		if u.Scheme != "http" || !c.AllowHTTP || e != nil || !(addr.IsPrivate() || addr.IsLoopback()) || !c.PathStyle {
			return nil, errS3Config
		}
	}
	c.Prefix = strings.Trim(c.Prefix, "/")
	if !bucketRE.MatchString(c.Bucket) || strings.Contains(c.Bucket, "..") || net.ParseIP(c.Bucket) != nil || !regionRE.MatchString(c.Region) || len(c.Prefix) > 512 ||
		c.PartMiB < 5 || c.PartMiB > 5120 || c.Timeout < 10 || c.Timeout > 86400 || c.AccessKey == "" || c.SecretKey == "" || strings.ContainsAny(c.AccessKey+c.SecretKey+c.Token, "\r\n\x00") {
		return nil, errS3Config
	}
	if c.Prefix != "" {
		for _, seg := range strings.Split(c.Prefix, "/") {
			if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "\\\r\n\x00") {
				return nil, errS3Config
			}
		}
		c.Prefix += "/"
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		b, e := os.ReadFile(c.CAFile)
		if e != nil {
			return nil, errS3Config
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(b) {
			return nil, errS3Config
		}
	}
	tr := &http.Transport{TLSClientConfig: cfg, DisableCompression: true, MaxIdleConnsPerHost: 2, IdleConnTimeout: 60 * time.Second,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second, ResponseHeaderTimeout: 2 * time.Minute}
	httpClient := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	creds := aws.Credentials{AccessKeyID: c.AccessKey, SecretAccessKey: c.SecretKey, SessionToken: c.Token, Source: "kibikv-backup"}
	client := s3.New(s3.Options{
		Region: c.Region, BaseEndpoint: aws.String(strings.TrimRight(c.Endpoint, "/")), UsePathStyle: c.PathStyle,
		HTTPClient: httpClient, RetryMaxAttempts: 3, RetryMode: aws.RetryModeStandard,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		Credentials:                aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil }),
	})
	target := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSuffix(c.Endpoint, "/")+"\n"+c.Bucket+"\n"+c.Prefix)))
	return &objectStore{client: client, transport: tr, bucket: c.Bucket, prefix: c.Prefix, target: target,
		part: c.PartMiB << 20, timeout: time.Duration(c.Timeout) * time.Second}, nil
}

func (s *objectStore) close() { s.transport.CloseIdleConnections() }

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(p)
}

func sumMD5(ctx context.Context, r io.ReaderAt, off, n int64) (*string, error) {
	h := md5.New()
	got, err := io.Copy(h, ctxReader{ctx, io.NewSectionReader(r, off, n)})
	if err != nil || got != n {
		return nil, errUpload
	}
	return aws.String(base64.StdEncoding.EncodeToString(h.Sum(nil))), nil
}

func (s *objectStore) put(ctx context.Context, key string, r io.ReaderAt, size int64, digest string) error {
	if size <= 0 || size > s.part*10000 || len(s.prefix+key) > 1024 {
		return errUpload
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	object := aws.String(s.prefix + key)
	meta := map[string]string{"codis-sha256": digest}
	content := aws.String("application/octet-stream")
	if strings.HasSuffix(key, ".json") {
		content = aws.String("application/json")
	}
	var err error
	if size <= s.part {
		checksum, e := sumMD5(ctx, r, 0, size)
		if e != nil {
			return e
		}
		_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: object, Body: io.NewSectionReader(r, 0, size),
			ContentLength: &size, ContentType: content, ContentMD5: checksum, Metadata: meta, IfNoneMatch: aws.String("*")})
	} else {
		err = s.multipart(ctx, object, r, size, content, meta)
	}
	// 写响应丢失或已存在时，同样要求完整读回匹配。不得覆盖同名的不同对象。
	if s.verify(ctx, key, size, digest) == nil {
		return nil
	}
	if err != nil {
		return errUpload
	}
	return errVerify
}
func (s *objectStore) verify(ctx context.Context, key string, size int64, digest string) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	rsp, e := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + key)})
	if e != nil {
		return errVerify
	}
	defer rsp.Body.Close()
	if rsp.ContentLength != nil && *rsp.ContentLength != size {
		return errVerify
	}
	h := sha256.New()
	n, e := io.Copy(h, io.LimitReader(rsp.Body, size+1))
	if e != nil || n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return errVerify
	}
	return nil
}

func (s *objectStore) multipart(ctx context.Context, key *string, r io.ReaderAt, size int64, content *string, meta map[string]string) error {
	u, e := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &s.bucket, Key: key, ContentType: content, Metadata: meta})
	if e != nil || aws.ToString(u.UploadId) == "" {
		return errUpload
	}
	complete := false
	defer func() {
		if !complete {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = s.client.AbortMultipartUpload(stop, &s3.AbortMultipartUploadInput{Bucket: &s.bucket, Key: key, UploadId: u.UploadId})
		}
	}()
	var parts []types.CompletedPart
	for start := int64(0); start < size; start += s.part {
		n, num := min(s.part, size-start), int32(len(parts)+1)
		checksum, e := sumMD5(ctx, r, start, n)
		if e != nil {
			return e
		}
		part, e := s.client.UploadPart(ctx, &s3.UploadPartInput{Bucket: &s.bucket, Key: key, UploadId: u.UploadId, PartNumber: &num,
			Body: io.NewSectionReader(r, start, n), ContentLength: &n, ContentMD5: checksum})
		if e != nil || aws.ToString(part.ETag) == "" {
			return errUpload
		}
		parts = append(parts, types.CompletedPart{ETag: part.ETag, PartNumber: &num})
	}
	_, e = s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: &s.bucket, Key: key, UploadId: u.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, IfNoneMatch: aws.String("*")})
	if e != nil {
		return errUpload
	}
	complete = true
	return nil
}
