package backends

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
)

type azureUpload struct {
	ctx        context.Context
	client     *blockblob.Client
	headers    *blob.HTTPHeaders
	conditions *blob.AccessConditions
	id         string
	blocks     []string
}

func (a *AzureBlobProcessor) openUpload(ctx context.Context, id, contentType string) (StreamProcessor, error) {
	client, err := a.newClient(url.PathEscape(a.prefix + id))
	if err != nil {
		return nil, errors.New("Azure Blob client initialization failed")
	}
	u := &azureUpload{
		ctx: ctx, client: client, id: id,
		headers: &blob.HTTPHeaders{BlobContentType: to.Ptr(contentType)},
		conditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: to.Ptr(azcore.ETagAny)},
		},
	}
	return &streamObject{upload: u, blockSize: 1 << 20}, nil
}

func (u *azureUpload) put(data []byte) error {
	_, err := u.client.Upload(u.ctx, streaming.NopCloser(bytes.NewReader(data)), &blockblob.UploadOptions{
		HTTPHeaders: u.headers, AccessConditions: u.conditions,
	})
	return azureUploadError(u.ctx, err)
}

func (u *azureUpload) stage(data []byte) error {
	if len(u.blocks) >= 50000 {
		return errors.New("Azure block limit exceeded")
	}
	// Block IDs for one blob have to be equal in length.
	id := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s-%05d", u.id, len(u.blocks))))
	_, err := u.client.StageBlock(u.ctx, id, streaming.NopCloser(bytes.NewReader(data)), nil)
	if err != nil {
		return azureUploadError(u.ctx, err)
	}
	u.blocks = append(u.blocks, id)
	return nil
}

func (u *azureUpload) complete() error {
	_, err := u.client.CommitBlockList(u.ctx, u.blocks, &blockblob.CommitBlockListOptions{
		HTTPHeaders: u.headers, AccessConditions: u.conditions,
	})
	return azureUploadError(u.ctx, err)
}

// Azure expires uncommitted blocks. Deleting a blob could remove another
// delivery when the conditional commit failed because the name was taken.
func (u *azureUpload) abort() {}
