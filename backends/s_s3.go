package backends

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/minio/minio-go/v7"
)

type s3Upload struct {
	ctx                                context.Context
	core                               minio.Core
	bucket, key, contentType, uploadID string
	parts                              []minio.CompletePart
}

func (s *S3Processor) openUpload(ctx context.Context, id, contentType string) (StreamProcessor, error) {
	u := &s3Upload{
		ctx: ctx, core: minio.Core{Client: s.client}, bucket: s.bucket,
		key: s.prefix + id, contentType: contentType,
	}
	return &streamObject{upload: u, blockSize: 5 << 20}, nil
}

func (u *s3Upload) put(data []byte) error {
	opts := minio.PutObjectOptions{ContentType: u.contentType, DisableMultipart: true}
	opts.SetMatchETagExcept("*")
	_, err := u.core.Client.PutObject(u.ctx, u.bucket, u.key, bytes.NewReader(data), int64(len(data)), opts)
	return err
}

func (u *s3Upload) stage(data []byte) error {
	if u.uploadID == "" {
		id, err := u.core.NewMultipartUpload(u.ctx, u.bucket, u.key, minio.PutObjectOptions{ContentType: u.contentType})
		if err != nil {
			return err
		}
		if id == "" {
			return errors.New("S3 returned an empty upload ID")
		}
		u.uploadID = id
	}
	number := len(u.parts) + 1
	if number > 10000 {
		return errors.New("S3 multipart limit exceeded")
	}
	part, err := u.core.PutObjectPart(u.ctx, u.bucket, u.key, u.uploadID, number,
		bytes.NewReader(data), int64(len(data)), minio.PutObjectPartOptions{})
	if err != nil {
		return err
	}
	if part.ETag == "" {
		return errors.New("S3 returned an empty part ETag")
	}
	u.parts = append(u.parts, minio.CompletePart{PartNumber: number, ETag: part.ETag})
	return nil
}

func (u *s3Upload) complete() error {
	// The create-only precondition belongs on CompleteMultipartUpload. The
	// SDK's high-level unknown-length PUT drops custom headers at this step.
	opts := minio.PutObjectOptions{}
	opts.SetMatchETagExcept("*")
	_, err := u.core.CompleteMultipartUpload(u.ctx, u.bucket, u.key, u.uploadID, u.parts, opts)
	return err
}

func (u *s3Upload) abort() {
	if u.uploadID == "" {
		return
	}
	// The message context has already been canceled. Limit cleanup separately.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := u.core.AbortMultipartUpload(ctx, u.bucket, u.key, u.uploadID); err != nil {
		Log().WithError(err).Warn("S3 multipart abort failed")
	}
}
