// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package minio

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/daytona/clients/cli/pkg/dockerignore"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const CONTEXT_TAR_FILE_NAME = "context.tar"

// contextTarPrefix names the per-run scratch archive ProcessDirectory writes
// inside the context directory.
const contextTarPrefix = ".daytona-context-"

// isContextArchiveFile takes a path relative to the context directory. Scratch
// archives are matched by prefix so that one left behind by an interrupted run
// is not swept into a later context, but only at the context root where they
// are created, so user files deeper in the tree are never hidden.
func isContextArchiveFile(relPath string) bool {
	if filepath.Base(relPath) == CONTEXT_TAR_FILE_NAME {
		return true
	}
	if filepath.Dir(relPath) != "." {
		return false
	}
	return strings.HasPrefix(relPath, contextTarPrefix) && strings.HasSuffix(relPath, ".tar")
}

type Client struct {
	minioClient *minio.Client
	bucket      string
}

func NewClient(endpoint, accessKey, secretKey, bucket string, useSSL bool, sessionToken string) (*Client, error) {
	minioClient, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, sessionToken),
		Secure: useSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create MinIO client: %w", err)
	}

	return &Client{
		minioClient: minioClient,
		bucket:      bucket,
	}, nil
}

func (c *Client) UploadFile(ctx context.Context, objectName string, data []byte) error {
	reader := bytes.NewReader(data)
	objectSize := int64(len(data))

	_, err := c.minioClient.PutObject(ctx, c.bucket, objectName, reader, objectSize, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
	})
	if err != nil {
		return fmt.Errorf("error uploading file: %w", err)
	}

	return nil
}

func (c *Client) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var objects []string

	objectCh := c.minioClient.ListObjects(ctx, c.bucket, minio.ListObjectsOptions{
		Prefix: prefix,
	})

	for object := range objectCh {
		if object.Err != nil {
			return nil, object.Err
		}
		objects = append(objects, object.Key)
	}

	return objects, nil
}

// ProcessContextPaths archives and uploads each context path, leaving out what the ignore rules
// of the build context exclude, and returns the hashes of the uploaded archives. A source that
// the rules exclude entirely is skipped and has no hash.
//
// A directory source is also filtered by the .dockerignore at its own root, as earlier versions
// filtered it, so that nothing they left out is uploaded now; the exception is the context
// root's .dockerignore when a Dockerfile-specific ignore file takes its place. A directory
// outside the build context, which only an explicit context path can name, is filtered by that
// file alone.
func (c *Client) ProcessContextPaths(ctx context.Context, contextPaths []string, rules *dockerignore.Rules, orgID string, existingObjects map[string]bool) ([]string, error) {
	contextHashes := []string{}
	for _, contextPath := range contextPaths {
		absPath, err := filepath.Abs(contextPath)
		if err != nil {
			return nil, fmt.Errorf("invalid context path %s: %w", contextPath, err)
		}

		fileInfo, err := os.Stat(absPath)
		if err != nil {
			return nil, fmt.Errorf("failed to access context path %s: %w", contextPath, err)
		}

		source, inside := rules.Source(absPath)
		if fileInfo.IsDir() && rules.AppliesOwn(absPath) {
			own, err := dockerignore.LoadOwn(absPath)
			if err != nil {
				return nil, err
			}
			if !inside {
				source, _ = own.Source(absPath)
			}
			source = source.WithOwn(own)
		}

		if fileInfo.IsDir() {
			if source.Excludes(".") && !source.MayIncludeBelow(".") {
				fmt.Printf("Excluding directory: %s\n", contextPath)
				continue
			}
			dirHashes, err := c.ProcessDirectory(ctx, absPath, orgID, existingObjects, source)
			if err != nil {
				return nil, fmt.Errorf("failed to process directory %s: %w", absPath, err)
			}
			contextHashes = append(contextHashes, dirHashes...)
			continue
		}

		if source.Excludes(".") || linkTargetExcluded(rules, absPath) {
			fmt.Printf("Excluding file: %s\n", contextPath)
			continue
		}
		hash, err := c.ProcessFile(ctx, absPath, orgID, existingObjects)
		if err != nil {
			return nil, fmt.Errorf("failed to process file %s: %w", absPath, err)
		}
		contextHashes = append(contextHashes, hash)
	}
	return contextHashes, nil
}

// linkTargetExcluded reports whether a file source is a link whose target the rules exclude.
// ProcessFile uploads the content of the target, so the target's own name must be kept too.
func linkTargetExcluded(rules *dockerignore.Rules, filePath string) bool {
	info, err := os.Lstat(filePath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := dockerignore.RealPath(filePath)
	if err != nil {
		return false
	}
	source, inside := rules.Source(target)
	return inside && source.Excludes(".")
}

// pendingDir is an excluded directory whose header is written only if an entry below it is kept.
type pendingDir struct {
	relPath string
	header  *tar.Header
}

// ProcessDirectory archives the directory at dirPath with the entries that ignore excludes left
// out, and uploads the archive unless storage already holds one with the same hash.
func (c *Client) ProcessDirectory(ctx context.Context, dirPath, orgID string, existingObjects map[string]bool, ignore dockerignore.Source) ([]string, error) {
	// Suggest an ignore file when a context without one is large
	dockerignoreExists := ignore.HasIgnoreFile()

	// Captured before the scratch archive exists. Creating and removing it
	// updates the context directory's mtime, which would otherwise land in the
	// archive and change the context hash on every run. Lstat matches what the
	// walk below reports for the root entry; a symlinked root is left alone
	// because its own mtime is not affected by writing into its target.
	rootInfo, err := os.Lstat(dirPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read context directory %s: %w", dirPath, err)
	}
	pinRootModTime := rootInfo.IsDir()

	// The scratch archive is written into the resolved directory, so that is the
	// one whose timestamp has to be restored. For a symlinked root it is not the
	// same file as rootInfo.
	targetInfo, err := os.Stat(dirPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read context directory %s: %w", dirPath, err)
	}

	tarFile, err := os.CreateTemp(dirPath, contextTarPrefix+"*.tar")
	if err != nil {
		return nil, fmt.Errorf("failed to create tar file in context directory %s: %w", dirPath, err)
	}
	tarPath := tarFile.Name()
	defer func() {
		if err := os.Remove(tarPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Printf("Warning: failed to remove temporary context archive %s: %v\n", tarPath, err)
			return
		}
		if err := os.Chtimes(dirPath, time.Time{}, targetInfo.ModTime()); err != nil {
			fmt.Printf("Warning: failed to restore timestamp of %s: %v\n", dirPath, err)
		}
	}()
	defer tarFile.Close()

	tw := tar.NewWriter(tarFile)
	defer tw.Close()

	fileCount := 0
	entryCount := 0
	totalSize := int64(0)

	warned := false
	var pending []pendingDir
	err = filepath.Walk(dirPath, func(file string, fi os.FileInfo, walkErr error) error {
		relPath, err := filepath.Rel(dirPath, file)
		if err != nil {
			return err
		}

		// Another run's scratch archive may be removed between listing and reading it.
		if isContextArchiveFile(relPath) {
			return nil
		}
		if walkErr != nil {
			// filepath.Walk lists a directory before it calls this function for it, and passes the
			// listing error to that call: an excluded directory that cannot be listed is left out
			// like any other.
			if fi != nil && fi.IsDir() && ignore.Excludes(relPath) && !ignore.MayIncludeBelow(relPath) {
				fmt.Printf("Excluding directory: %s\n", relPath)
				return filepath.SkipDir
			}
			return walkErr
		}

		// The walk lists a directory before its entries, so the pending directories that are
		// not parents of this entry had nothing kept below them.
		for len(pending) > 0 && !isBelow(relPath, pending[len(pending)-1].relPath) {
			pending = pending[:len(pending)-1]
		}

		// Decided before a header is built: an excluded entry that cannot be archived, such as a
		// socket, is left out like any other.
		if ignore.Excludes(relPath) {
			if fi.IsDir() && ignore.MayIncludeBelow(relPath) {
				// A later "!" rule may keep something inside; write this directory only then.
				header, err := entryHeader(file, relPath, fi)
				if err != nil {
					return err
				}
				pending = append(pending, pendingDir{relPath: relPath, header: header})
				return nil
			}
			if fi.IsDir() {
				fmt.Printf("Excluding directory: %s\n", relPath)
				return filepath.SkipDir
			}
			fmt.Printf("Excluding file: %s\n", relPath)
			return nil
		}

		header, err := entryHeader(file, relPath, fi)
		if err != nil {
			return err
		}
		if file == dirPath && pinRootModTime {
			header.ModTime = rootInfo.ModTime()
		}

		for _, dir := range pending {
			if err := tw.WriteHeader(dir.header); err != nil {
				return err
			}
		}
		pending = nil

		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		entryCount++

		// Write file contents if regular file
		if fi.Mode().IsRegular() {
			fileCount++
			totalSize += fi.Size()

			if fileCount%1000 == 0 {
				fmt.Printf("Processing... %d files, %.2f MB total\n", fileCount, float64(totalSize)/(1024*1024))
			}

			// Warn if context is getting very large (only warn once)
			if totalSize > 100*1024*1024 && !dockerignoreExists && !warned {
				fmt.Printf("Warning: Context size exceeds 100MB. Consider adding a .dockerignore file to exclude unnecessary files.\n")
				warned = true
			}

			f, err := os.Open(file)
			if err != nil {
				return err
			}
			defer f.Close()

			_, err = io.Copy(tw, f)
			return err
		}
		return nil
	})

	if err != nil {
		if strings.Contains(err.Error(), "write too long") {
			return nil, fmt.Errorf("context directory is too large for tar archive. Please create a .dockerignore file to exclude large directories like .git, node_modules, dist, etc. Original error: %w", err)
		}
		return nil, fmt.Errorf("failed to process directory: %w", err)
	}

	if entryCount == 0 {
		// Everything in the directory is excluded, so it adds nothing to the context.
		fmt.Printf("Excluding directory: %s\n", dirPath)
		return nil, nil
	}

	fmt.Printf("Context processing complete: %d files, %.2f MB total\n", fileCount, float64(totalSize)/(1024*1024))

	// Seek to start of tar file before calculating hash
	if _, err := tarFile.Seek(0, 0); err != nil {
		return nil, fmt.Errorf("failed to seek tar file: %w", err)
	}

	// Calculate hash of tar contents
	hasher := sha256.New()
	if _, err := io.Copy(hasher, tarFile); err != nil {
		return nil, fmt.Errorf("failed to hash tar: %w", err)
	}
	hash := hex.EncodeToString(hasher.Sum(nil))

	objectName := fmt.Sprintf("%s/%s", orgID, hash)
	if _, exists := existingObjects[objectName]; !exists {
		err = c.CreateDirectory(ctx, objectName)
		if err != nil {
			return nil, err
		}

		if _, err := tarFile.Seek(0, 0); err != nil {
			return nil, fmt.Errorf("failed to seek tar file: %w", err)
		}

		tarContent, err := io.ReadAll(tarFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read tar file: %w", err)
		}

		err = c.UploadFile(ctx, fmt.Sprintf("%s/%s", objectName, CONTEXT_TAR_FILE_NAME), tarContent)
		if err != nil {
			return nil, fmt.Errorf("failed to upload tar: %w", err)
		}
	} else {
		fmt.Printf("Directory %s with hash %s already exists in storage\n", dirPath, hash)
	}

	return []string{hash}, nil
}

// entryHeader builds the archive header of one entry of a directory source. A link is stored
// with its target.
func entryHeader(file, relPath string, fi os.FileInfo) (*tar.Header, error) {
	link := ""
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(file)
		if err != nil {
			return nil, err
		}
		link = target
	}
	header, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return nil, err
	}
	header.Name = relPath
	return header, nil
}

// isBelow reports whether relPath lies inside the directory dir, both relative to the same root.
func isBelow(relPath, dir string) bool {
	return dir == "." || strings.HasPrefix(relPath, dir+string(filepath.Separator))
}

func (c *Client) ProcessFile(ctx context.Context, filePath, orgID string, existingObjects map[string]bool) (string, error) {
	fileContent, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}

	hasher := sha256.New()
	hasher.Write(fileContent)
	hash := hex.EncodeToString(hasher.Sum(nil))

	objectName := fmt.Sprintf("%s/%s", orgID, hash)
	if _, exists := existingObjects[objectName]; !exists {
		var tarBuffer bytes.Buffer
		tarWriter := tar.NewWriter(&tarBuffer)

		fileName := filepath.Base(filePath)

		fileInfo, err := os.Stat(filePath)
		if err != nil {
			return "", fmt.Errorf("failed to stat file: %w", err)
		}

		header, err := tar.FileInfoHeader(fileInfo, "")
		if err != nil {
			return "", fmt.Errorf("failed to create tar header: %w", err)
		}
		header.Name = fileName

		if err := tarWriter.WriteHeader(header); err != nil {
			return "", fmt.Errorf("failed to write tar header: %w", err)
		}

		if _, err := tarWriter.Write(fileContent); err != nil {
			return "", fmt.Errorf("failed to write file to tar: %w", err)
		}

		if err := tarWriter.Close(); err != nil {
			return "", fmt.Errorf("failed to close tar writer: %w", err)
		}

		err = c.CreateDirectory(ctx, objectName)
		if err != nil {
			return "", err
		}

		// Upload tar file instead of raw content
		err = c.UploadFile(ctx, fmt.Sprintf("%s/%s", objectName, CONTEXT_TAR_FILE_NAME), tarBuffer.Bytes())
		if err != nil {
			return "", err
		}
	} else {
		fmt.Printf("File %s with hash %s already exists in storage - skipping\n", filePath, hash)
	}

	return hash, nil
}

func (c *Client) CreateDirectory(ctx context.Context, directoryPath string) error {
	// Ensure the directory path ends with a slash to represent a directory
	if !strings.HasSuffix(directoryPath, "/") {
		directoryPath = directoryPath + "/"
	}

	// Create an empty object to represent the directory
	emptyContent := []byte{}
	reader := bytes.NewReader(emptyContent)
	_, err := c.minioClient.PutObject(ctx, c.bucket, directoryPath, reader, 0, minio.PutObjectOptions{
		ContentType: "application/directory",
	})
	if err != nil {
		return fmt.Errorf("error creating directory marker: %w", err)
	}

	return nil
}
