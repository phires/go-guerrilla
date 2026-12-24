package backends

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
)

func init() {
	processors["s3"] = S3
}

// S3ProcessorConfig configures one S3 destination. TLS is on by default.
// Leave all credential fields unset to use AWS environment variables.
type S3ProcessorConfig struct {
	Endpoint        string `json:"s3_endpoint"`
	BucketName      string `json:"s3_bucket_name"`
	Region          string `json:"s3_region"`
	Prefix          string `json:"s3_prefix"`
	UseTLS          bool   `json:"s3_use_tls"`
	CreateBucket    bool   `json:"s3_create_bucket"`
	AccessKeyID     string `json:"s3_access_key_id"`
	SecretAccessKey string `json:"s3_secret_access_key"`
	SessionToken    string `json:"s3_session_token"`
}

// S3Processor reuses a client and its connections for the lifetime of a worker.
type S3Processor struct {
	client    *minio.Client
	transport *http.Transport
	bucket    string
	prefix    string
}

func (s *S3Processor) Initialize(backendConfig BackendConfig) error {
	// ExtractConfig silently ignores wrong types for fields tagged omitempty.
	// Apply defaults first so an invalid prefix or credential fails startup.
	settings := BackendConfig{
		"s3_region":            "",
		"s3_prefix":            "",
		"s3_use_tls":           true,
		"s3_create_bucket":     false,
		"s3_access_key_id":     "",
		"s3_secret_access_key": "",
		"s3_session_token":     "",
	}
	maps.Copy(settings, backendConfig)
	var cfg S3ProcessorConfig
	if _, err := Svc.ExtractConfig(settings, &cfg); err != nil {
		return err
	}
	if err := s3utils.CheckValidBucketNameStrict(cfg.BucketName); err != nil {
		return fmt.Errorf("s3_bucket_name: %w", err)
	}
	// Leave room for the 32-byte hexadecimal ID produced by Hasher.
	if err := s3utils.CheckValidObjectNamePrefix(cfg.Prefix + strings.Repeat("0", 32)); err != nil {
		return fmt.Errorf("s3_prefix: %w", err)
	}

	// Never mix credential sources or fall back to anonymous uploads.
	if cfg.AccessKeyID == "" && cfg.SecretAccessKey == "" && cfg.SessionToken == "" {
		cfg.AccessKeyID = os.Getenv("AWS_ACCESS_KEY_ID")
		cfg.SecretAccessKey = os.Getenv("AWS_SECRET_ACCESS_KEY")
		cfg.SessionToken = os.Getenv("AWS_SESSION_TOKEN")
	}
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return errors.New("S3 requires both s3_access_key_id and s3_secret_access_key, or AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
	}

	transport, err := minio.DefaultTransport(cfg.UseTLS)
	if err != nil {
		return err
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, cfg.SessionToken),
		Secure:    cfg.UseTLS,
		Region:    cfg.Region,
		Transport: transport,
	})
	if err != nil {
		return fmt.Errorf("s3_endpoint: %w", err)
	}

	// A writer with only PutObject permission cannot check for the bucket.
	if cfg.CreateBucket {
		ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
		defer cancel()
		exists, err := client.BucketExists(ctx, cfg.BucketName)
		if err == nil && !exists {
			err = client.MakeBucket(ctx, cfg.BucketName, minio.MakeBucketOptions{Region: cfg.Region})
		}
		if err != nil {
			transport.CloseIdleConnections()
			return fmt.Errorf("S3 bucket setup: %w", err)
		}
	}
	s.client, s.transport = client, transport
	s.bucket, s.prefix = cfg.BucketName, cfg.Prefix
	return nil
}

func (s *S3Processor) Shutdown() error {
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
	return nil
}

func (s *S3Processor) put(ctx context.Context, id string, body io.Reader, size int64) error {
	opts := minio.PutObjectOptions{ContentType: mailContentType, DisableMultipart: true}
	opts.SetMatchETagExcept("*") // Never overwrite an earlier delivery.
	_, err := s.client.PutObject(ctx, s.bucket, s.prefix+id, body, size, opts)
	if err != nil {
		return fmt.Errorf("S3 upload: %w", err)
	}
	return nil
}

// S3 saves one complete message per SMTP transaction to an S3 bucket.
func S3() Decorator {
	return objectStorage(&S3Processor{})
}
