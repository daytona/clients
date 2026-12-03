// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"archive/tar"
	"context"
	"crypto/md5"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	"github.com/daytona/clients/sdk-go/pkg/errors"
)

// Upload tuning, kept in step with the Python and TypeScript SDKs.
// uploadPartSize is the S3 part size and cannot go below 5 MiB: S3 rejects any
// part but the last one under that limit with EntityTooSmall. A part is buffered
// before its request is sent, so uploadRequestTimeout only covers that part's
// transfer, which at 5 MiB / 2 min tolerates ~44 KB/s per part.
//
// uploadRetryTimeout, not uploadMaxAttempts, is what bounds a stalled connection.
// It is a deadline on the whole request including its retries, so an attempt that
// is still in flight when the budget runs out is cancelled rather than allowed to
// run a further uploadRequestTimeout past it. Failures that come back quickly, such
// as 503 SlowDown, cost almost no budget and keep the full attempt allowance.
//
// uploadAbortTimeout gives the abort of a failed multipart upload a context of its
// own. The transfer manager reuses the caller's context for that abort when this is
// zero, so a cancelled or timed-out upload would never reach AbortMultipartUpload and
// would leave paid-for parts behind in the bucket.
const (
	uploadPartSize       = 5 * 1024 * 1024
	uploadConcurrency    = 4
	uploadRequestTimeout = 2 * time.Minute
	uploadRetryTimeout   = 4 * time.Minute
	uploadAbortTimeout   = 30 * time.Second
	uploadMaxAttempts    = 10
	uploadMaxBackoff     = 15 * time.Second
)

// errUploadFinished closes the read side of the pipe once the upload is over. The tar
// goroutine may still be blocked writing, and this makes the resulting write failure
// distinguishable from a genuine archiving error.
var errUploadFinished = stderrors.New("upload finished")

const retryBudgetMiddlewareID = "DaytonaUploadRetryBudget"

// withRetryBudget bounds each S3 operation, retries included, at budget. Initialize
// runs once per operation rather than once per attempt, so the deadline covers the
// whole retry sequence. This client only uploads and reads metadata; a streaming
// download would need the cancel deferred past the caller's read instead.
func withRetryBudget(budget time.Duration) func(*middleware.Stack) error {
	return func(stack *middleware.Stack) error {
		return stack.Initialize.Add(
			middleware.InitializeMiddlewareFunc(
				retryBudgetMiddlewareID,
				func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (
					middleware.InitializeOutput, middleware.Metadata, error,
				) {
					ctx, cancel := context.WithTimeout(ctx, budget)
					defer cancel()

					return next.HandleInitialize(ctx, in)
				},
			),
			middleware.Before,
		)
	}
}

// newUploadClient builds the S3 client used for context uploads. The durations are
// parameters so tests can drive the real configuration on a compressed timescale.
func newUploadClient(config objectStorageConfig, requestTimeout, retryBudget, maxBackoff time.Duration) *s3.Client {
	var sessionToken *string
	if config.SessionToken != nil && *config.SessionToken != "" {
		sessionToken = config.SessionToken
	}

	creds := credentials.NewStaticCredentialsProvider(
		config.AccessKeyID,
		config.SecretAccessKey,
		aws.ToString(sessionToken),
	)

	return s3.New(s3.Options{
		Region:       config.Region,
		Credentials:  creds,
		BaseEndpoint: aws.String(config.EndpointURL),
		UsePathStyle: true,
		HTTPClient:   awshttp.NewBuildableClient().WithTimeout(requestTimeout),
		Retryer: retry.NewStandard(func(o *retry.StandardOptions) {
			o.MaxAttempts = uploadMaxAttempts
			o.MaxBackoff = maxBackoff
		}),
		APIOptions: []func(*middleware.Stack) error{withRetryBudget(retryBudget)},
	})
}

// objectStorageConfig holds configuration for S3-compatible object storage.
type objectStorageConfig struct {
	EndpointURL     string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    *string
	BucketName      string
	Region          string
}

// objectStorage handles S3-compatible object storage operations for uploading
// build contexts and other artifacts. This is used internally by the SDK.
type objectStorage struct {
	client     *s3.Client
	bucketName string
}

// NewObjectStorage creates a new objectStorage instance.
//
// This is used internally by the SDK for uploading build contexts.
func NewObjectStorage(config objectStorageConfig) *objectStorage {
	bucketName := config.BucketName
	if bucketName == "" {
		bucketName = "daytona-volume-builds"
	}

	return &objectStorage{
		client:     newUploadClient(config, uploadRequestTimeout, uploadRetryTimeout, uploadMaxBackoff),
		bucketName: bucketName,
	}
}

// Upload uploads a file or directory to object storage as a tar archive.
//
// The content is hashed and deduplicated - if the same content exists, it returns
// the existing hash without re-uploading.
//
// Parameters:
//   - path: Local path to the file or directory
//   - organizationID: Organization identifier for the storage prefix
//   - archiveBasePath: Base path within the tar archive
//
// Returns the content hash (used as identifier) or an error.
func (objStorage *objectStorage) Upload(ctx context.Context, path, organizationID, archiveBasePath string) (string, error) {
	return objStorage.uploadContext(ctx, path, organizationID, archiveBasePath, "")
}

// uploadContext uploads a build context source like [objectStorage.Upload]. Entries excluded by
// the .dockerignore at dockerignorePath are left out of both the archive and its hash; without a
// .dockerignore, or with one that has no rules, both are exactly what Upload produces.
func (objStorage *objectStorage) uploadContext(
	ctx context.Context, path, organizationID, archiveBasePath, dockerignorePath string,
) (string, error) {
	// Check if path exists
	info, err := objStorage.statPath(path)
	if err != nil {
		return "", errors.NewDaytonaError(fmt.Sprintf("Path does not exist: %s", path), 0, nil)
	}
	// Rejected with or without a .dockerignore, rather than uploaded as an empty context.
	if !info.IsDir() && !info.Mode().IsRegular() {
		return "", errors.NewDaytonaError(fmt.Sprintf("Path is not a regular file or directory: %s", path), 0, nil)
	}

	ignore, err := loadDockerignore(dockerignorePath)
	if err != nil {
		return "", err
	}

	var entries []contextEntry
	var pathHash string
	if ignore == nil {
		pathHash, err = objStorage.computeHashForPath(path, archiveBasePath)
	} else {
		entries, err = ignore.contextEntries(path, archiveBasePath)
		if err != nil {
			return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to list build context: %v", err), 0, nil)
		}
		pathHash, err = hashContextEntries(entries, archiveBasePath)
		if err != nil {
			return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to hash build context: %v", err), 0, nil)
		}
	}
	if err != nil {
		return "", err
	}

	// Define the S3 prefix
	prefix := fmt.Sprintf("%s/%s/", organizationID, pathHash)
	s3Key := prefix + "context.tar"

	// Check if it already exists in S3
	exists, err := objStorage.folderExistsInS3(ctx, prefix)
	if err != nil {
		return "", err
	}
	if exists {
		return pathHash, nil
	}

	// Upload to S3
	if ignore == nil {
		err = objStorage.uploadAsTar(ctx, s3Key, path, archiveBasePath)
	} else {
		err = objStorage.uploadTarStream(ctx, s3Key, func(w io.Writer) error {
			return writeContextEntries(w, entries)
		})
	}
	if err != nil {
		return "", err
	}

	return pathHash, nil
}

// statPath gets file info for a path
func (objStorage *objectStorage) statPath(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

// computeHashForPath computes MD5 hash for a file or directory
func (objStorage *objectStorage) computeHashForPath(pathStr, archiveBasePath string) (string, error) {
	absPath, err := filepath.Abs(pathStr)
	if err != nil {
		return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to get absolute path: %v", err), 0, nil)
	}

	hasher := md5.New()

	fileInfo, err := os.Stat(absPath)
	if err != nil {
		return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to stat path: %v", err), 0, nil)
	}

	if fileInfo.IsDir() {
		// Hash directory recursively
		err = filepath.Walk(absPath, func(filePath string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !isContextFileType(info) {
				return nil
			}

			// Get relative path for consistent hashing
			relPath, err := filepath.Rel(absPath, filePath)
			if err != nil {
				return err
			}

			// Combine archive base path with relative path
			archivePath := archiveBasePath
			if relPath != "." {
				archivePath = filepath.Join(archiveBasePath, relPath)
			}

			// Write path to hash
			hasher.Write([]byte(archivePath + "\n"))

			if info.Mode()&os.ModeSymlink != 0 {
				// A link is archived as a link, so it is hashed by its target path, never as a
				// regular file holding its target's contents.
				target, err := os.Readlink(filePath)
				if err != nil {
					return err
				}
				hasher.Write([]byte("\x00symlink\x00" + target + "\n"))
				return nil
			}

			if !info.IsDir() {
				// Hash file contents
				f, err := os.Open(filePath)
				if err != nil {
					return err
				}
				defer f.Close()

				if _, err := io.Copy(hasher, f); err != nil {
					return err
				}
			}

			return nil
		})
		if err != nil {
			return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to hash directory: %v", err), 0, nil)
		}
	} else if !fileInfo.Mode().IsRegular() {
		return "", errors.NewDaytonaError(fmt.Sprintf("Path is not a regular file or directory: %s", pathStr), 0, nil)
	} else {
		// Hash single file
		hasher.Write([]byte(archiveBasePath + "\n"))
		f, err := os.Open(absPath)
		if err != nil {
			return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to open file: %v", err), 0, nil)
		}
		defer f.Close()

		if _, err := io.Copy(hasher, f); err != nil {
			return "", errors.WrapDaytonaError(err, fmt.Sprintf("Failed to hash file: %v", err), 0, nil)
		}
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// folderExistsInS3 checks if a folder exists in S3
func (objStorage *objectStorage) folderExistsInS3(ctx context.Context, prefix string) (bool, error) {
	result, err := objStorage.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:  aws.String(objStorage.bucketName),
		Prefix:  aws.String(prefix),
		MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return false, errors.WrapDaytonaError(err, fmt.Sprintf("Failed to check S3 folder: %v", err), 0, nil)
	}

	return len(result.Contents) > 0, nil
}

// uploadAsTar creates a tar archive and uploads it to S3.
//
// The archive is streamed straight into a multipart upload, so only a bounded
// number of parts is ever held in memory regardless of how large the context is.
func (objStorage *objectStorage) uploadAsTar(ctx context.Context, s3Key, sourcePath, archiveBasePath string) error {
	absPath, err := filepath.Abs(sourcePath)
	if err != nil {
		return errors.WrapDaytonaError(err, fmt.Sprintf("Failed to get absolute path: %v", err), 0, nil)
	}

	fileInfo, err := os.Stat(absPath)
	if err != nil {
		return errors.WrapDaytonaError(err, fmt.Sprintf("Failed to stat path: %v", err), 0, nil)
	}

	return objStorage.uploadTarStream(ctx, s3Key, func(w io.Writer) error {
		return writeTarArchive(w, absPath, fileInfo, archiveBasePath)
	})
}

// uploadTarStream streams the tar archive that writeArchive produces into a multipart upload.
func (objStorage *objectStorage) uploadTarStream(ctx context.Context, s3Key string, writeArchive func(io.Writer) error) error {
	reader, writer := io.Pipe()
	tarErrCh := make(chan error, 1)
	go func() {
		tarErr := writeArchive(writer)
		tarErrCh <- tarErr
		_ = writer.CloseWithError(tarErr)
	}()

	uploader := transfermanager.New(objStorage.client, func(o *transfermanager.Options) {
		o.PartSizeBytes = uploadPartSize
		o.MultipartUploadThreshold = uploadPartSize
		o.Concurrency = uploadConcurrency
		o.FailTimeout = uploadAbortTimeout
	})

	_, uploadErr := uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket:      aws.String(objStorage.bucketName),
		Key:         aws.String(s3Key),
		Body:        reader,
		ContentType: aws.String("application/x-tar"),
	})

	// Unblock the archiver if the upload gave up before draining the pipe.
	_ = reader.CloseWithError(errUploadFinished)
	tarErr := <-tarErrCh

	// A tar error that is just the pipe reporting this closure back to the writer says
	// nothing about why the upload stopped, so the upload error stays the reported one.
	if tarErr != nil && !stderrors.Is(tarErr, errUploadFinished) {
		return errors.WrapDaytonaError(tarErr, fmt.Sprintf("Failed to create tar archive: %v", tarErr), 0, nil)
	}
	if uploadErr != nil {
		return errors.WrapDaytonaError(uploadErr, fmt.Sprintf("Failed to upload to S3: %v", uploadErr), 0, nil)
	}

	return nil
}

// writeTarArchive writes sourcePath into w as a tar stream.
func writeTarArchive(w io.Writer, absPath string, fileInfo os.FileInfo, archiveBasePath string) error {
	tarWriter := tar.NewWriter(w)

	var err error

	if fileInfo.IsDir() {
		// Add directory contents to tar
		err = filepath.Walk(absPath, func(filePath string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !isContextFileType(info) {
				return nil
			}

			// Get relative path
			relPath, err := filepath.Rel(absPath, filePath)
			if err != nil {
				return err
			}

			// Combine archive base path with relative path
			tarPath := archiveBasePath
			if relPath != "." {
				tarPath = filepath.Join(archiveBasePath, relPath)
			}

			// A symlink is archived as the link itself, never followed, as the other SDKs archive it.
			link := ""
			if info.Mode()&os.ModeSymlink != 0 {
				if link, err = os.Readlink(filePath); err != nil {
					return err
				}
			}

			// Create tar header
			header, err := tar.FileInfoHeader(info, link)
			if err != nil {
				return err
			}
			header.Name = tarPath

			// Write header
			if err := tarWriter.WriteHeader(header); err != nil {
				return err
			}

			// Write file contents if it's a regular file
			if info.Mode().IsRegular() {
				f, err := os.Open(filePath)
				if err != nil {
					return err
				}
				defer f.Close()

				if _, err := io.Copy(tarWriter, f); err != nil {
					return err
				}
			}

			return nil
		})
		if err != nil {
			return err
		}
	} else {
		// Add single file to tar
		f, err := os.Open(absPath)
		if err != nil {
			return fmt.Errorf("failed to open file: %w", err)
		}
		defer f.Close()

		header, err := tar.FileInfoHeader(fileInfo, "")
		if err != nil {
			return fmt.Errorf("failed to create tar header: %w", err)
		}
		header.Name = archiveBasePath

		if err := tarWriter.WriteHeader(header); err != nil {
			return fmt.Errorf("failed to write tar header: %w", err)
		}

		if _, err := io.Copy(tarWriter, f); err != nil {
			return fmt.Errorf("failed to write file to tar: %w", err)
		}
	}

	if err := tarWriter.Close(); err != nil {
		return fmt.Errorf("failed to close tar writer: %w", err)
	}

	return nil
}

// writeContextEntries writes the entries of a filtered build context into w as a tar stream.
// Entries are named and described as writeTarArchive names and describes them, except that a
// symlink is stored as a link rather than with the contents of its target.
func writeContextEntries(w io.Writer, entries []contextEntry) error {
	tarWriter := tar.NewWriter(w)
	for _, entry := range entries {
		if err := writeContextEntry(tarWriter, entry); err != nil {
			return err
		}
	}
	if err := tarWriter.Close(); err != nil {
		return fmt.Errorf("failed to close tar writer: %w", err)
	}
	return nil
}

func writeContextEntry(tarWriter *tar.Writer, entry contextEntry) error {
	link := ""
	if entry.info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(entry.localPath)
		if err != nil {
			return err
		}
		link = target
	}
	header, err := tar.FileInfoHeader(entry.info, link)
	if err != nil {
		return err
	}
	header.Name = filepath.ToSlash(entry.archivePath)
	if err := tarWriter.WriteHeader(header); err != nil {
		return err
	}
	if !entry.info.Mode().IsRegular() {
		return nil
	}

	f, err := os.Open(entry.localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tarWriter, f)
	return err
}

// PushAccessCredentials holds temporary credentials for uploading to object storage.
//
// These credentials are obtained from the API and used for uploading build contexts
// when creating snapshots with custom [DockerImage] definitions.
type PushAccessCredentials struct {
	StorageURL     string `json:"storageUrl"`
	AccessKey      string `json:"accessKey"`
	Secret         string `json:"secret"`
	SessionToken   string `json:"sessionToken"`
	Bucket         string `json:"bucket"`
	OrganizationID string `json:"organizationId"`
	Region         string `json:"region"`
}
