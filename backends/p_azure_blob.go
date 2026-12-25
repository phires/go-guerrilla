package backends

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
)

func init() {
	processors["azureblob"] = AzureBlob
}

var (
	azureAccountName   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	azureContainerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

// AzureBlobProcessorConfig selects an existing container. An explicit account
// uses Microsoft Entra ID. Otherwise the connection string supplies the account.
type AzureBlobProcessorConfig struct {
	StorageAccount string `json:"azure_storage_account"`
	Container      string `json:"azure_container"`
	Prefix         string `json:"azure_prefix"`
}

// AzureBlobProcessor uses the SDK's block blob client, scoped to a single
// object URL. The SDK's HTTP transport is shared across uploads.
type AzureBlobProcessor struct {
	prefix    string
	newClient func(escapedName string) (*blockblob.Client, error)
}

func (a *AzureBlobProcessor) Initialize(backendConfig BackendConfig) error {
	settings := BackendConfig{"azure_storage_account": "", "azure_prefix": ""}
	maps.Copy(settings, backendConfig)
	var cfg AzureBlobProcessorConfig
	if _, err := Svc.ExtractConfig(settings, &cfg); err != nil {
		return err
	}
	if !azureContainerName.MatchString(cfg.Container) || strings.Contains(cfg.Container, "--") {
		return errors.New("invalid azure_container: expected a lowercase Azure container name")
	}
	// Reserve 32 characters of the blob name for the Hasher ID.
	if !utf8.ValidString(cfg.Prefix) || utf8.RuneCountInString(cfg.Prefix) > 1024-32 || strings.ContainsAny(cfg.Prefix, "\x00\r\n") {
		return errors.New("invalid azure_prefix")
	}
	a.prefix = cfg.Prefix

	if cfg.StorageAccount != "" {
		if !azureAccountName.MatchString(cfg.StorageAccount) {
			return errors.New("invalid azure_storage_account: expected 3-24 lowercase letters or digits")
		}
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return fmt.Errorf("Azure Blob credential: %w", err)
		}
		base := "https://" + cfg.StorageAccount + ".blob.core.windows.net/" + cfg.Container + "/"
		a.newClient = func(name string) (*blockblob.Client, error) {
			return blockblob.NewClient(base+name, cred, nil)
		}
		return nil
	}

	conn := os.Getenv("AZURE_STORAGE_CONNECTION_STRING")
	if conn == "" {
		return errors.New("AzureBlob requires azure_storage_account or AZURE_STORAGE_CONNECTION_STRING")
	}
	// The SDK can fall back to an anonymous client for empty credentials.
	for field := range strings.SplitSeq(conn, ";") {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "AccountName", "AccountKey", "SharedAccessSignature":
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("empty %s in AZURE_STORAGE_CONNECTION_STRING", key)
			}
		}
	}
	a.newClient = func(name string) (*blockblob.Client, error) {
		return blockblob.NewClientFromConnectionString(conn, cfg.Container, name, nil)
	}
	// Parse the connection string locally at startup. Never log it or a SAS URL.
	client, err := a.newClient("check")
	if err != nil {
		return errors.New("invalid AZURE_STORAGE_CONNECTION_STRING")
	}
	u, err := url.Parse(client.URL())
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("invalid BlobEndpoint in AZURE_STORAGE_CONNECTION_STRING")
	}
	// Allow HTTP only for a local Azurite emulator.
	if u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return errors.New("Azure Blob requires HTTPS except on a loopback address")
	}
	return nil
}

func (a *AzureBlobProcessor) put(ctx context.Context, id string, body io.Reader, _ int64) error {
	client, err := a.newClient(url.PathEscape(a.prefix + id))
	if err != nil {
		return errors.New("Azure Blob client initialization failed")
	}
	_, err = client.UploadStream(ctx, body, &blockblob.UploadStreamOptions{
		Concurrency: 1, // bound buffering per worker, even for large MIME attachments
		HTTPHeaders: &blob.HTTPHeaders{BlobContentType: to.Ptr(mailContentType)},
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: to.Ptr(azcore.ETagAny)},
		},
	})
	return azureUploadError(ctx, err)
}

func azureUploadError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	// SDK errors can include the full request URL, including a SAS token.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var resp *azcore.ResponseError
	if errors.As(err, &resp) {
		return fmt.Errorf("Azure Blob upload failed (HTTP %d, %s)", resp.StatusCode, resp.ErrorCode)
	}
	return fmt.Errorf("Azure Blob upload failed (%T)", err)
}

// AzureBlob saves one complete message per SMTP transaction as a block blob.
func AzureBlob() Decorator {
	return objectStorage(&AzureBlobProcessor{})
}
