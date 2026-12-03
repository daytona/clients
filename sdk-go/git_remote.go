// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"math"
	"net/http"
	"time"

	wire "go.daytona.com/sdk/v2/internal/gen/toolbox"
)

// GitCloneOptions configures a clone. Nil options uses a full clone and a
// 30-minute request deadline, independently of the client's request timeout.
type GitCloneOptions struct {
	// Branch selects a branch when CommitID is absent.
	Branch string
	// CommitID detaches the clone at this commit.
	CommitID string
	// Depth selects a positive shallow depth; zero omits it.
	Depth int
	// InsecureSkipTLS disables certificate checks only for this clone.
	InsecureSkipTLS bool
	// Username authenticates to the remote. The SDK sends a non-empty Username
	// and Password as given, but the sandbox uses them only as a pair: with just
	// one of them the clone runs without credentials.
	Username string
	// Password authenticates to the remote. For a personal access token, set
	// Username to "git" and Password to the token.
	Password string
	// Timeout replaces the total request deadline; zero defaults to 30 minutes,
	// NoTimeout disables it. The caller context always bounds the request.
	// Expiry ends the SDK's wait, not the clone (see [Git.Clone]).
	Timeout time.Duration
}

// GitCredentialOptions selects a remote and its authentication.
type GitCredentialOptions struct {
	// Username authenticates to the remote. The SDK sends a non-empty Username
	// and Password as given, but the sandbox uses them only as a pair: with just
	// one of them the operation runs without credentials.
	Username string
	// Password authenticates to the remote. For a personal access token, set
	// Username to "git" and Password to the token.
	Password string
	// Branch names the branch: for Pull it must be the checked-out branch
	// (otherwise ErrBadRequest); for Push, empty pushes the checked-out branch.
	Branch string
	// Remote names a remote configured in the repository, not a URL. Empty
	// means origin, except for a Pull with no Branch, which then pulls the
	// checked-out branch's configured upstream.
	Remote string
	// Timeout replaces the total request deadline; zero defaults to 30 minutes,
	// NoTimeout disables it. Context cancellation remains effective. Expiry
	// ends the SDK's wait, not the pull or push in the sandbox.
	Timeout time.Duration
}

// GitPushOptions configures push credentials and upstream tracking.
type GitPushOptions struct {
	// GitCredentialOptions selects credentials, branch, remote and timeout.
	GitCredentialOptions
	// SetUpstream sets upstream tracking; default false.
	SetUpstream bool
}

// Clone clones url into path. Depth and Timeout are validated locally.
//
// A timeout ends the SDK's wait, not the clone in the sandbox: a clone that
// times out can keep running and leave path behind, and a retry into the same
// path then fails because it is not empty. Clone into a new path, or remove
// the old one first.
func (g *Git) Clone(ctx context.Context, url, path string, opts *GitCloneOptions) error {
	options := GitCloneOptions{}
	if opts != nil {
		options = *opts
	}
	if options.Depth < 0 || int64(options.Depth) > math.MaxInt32 {
		return badRequest("Depth must be a positive int32, or zero to omit")
	}
	credentials, err := gitCredentials(GitCredentialOptions{
		Username: options.Username, Password: options.Password, Timeout: options.Timeout,
	})
	if err != nil {
		return err
	}
	body := wire.CloneRequest{
		Url: &url, Path: &path, Branch: gitOptional(options.Branch), CommitId: gitOptional(options.CommitID),
		Username: credentials.Username, Password: credentials.Password,
	}
	if options.Depth != 0 {
		depth := int32(options.Depth) // Checked against the wire int32 range above.
		body.Depth = &depth
	}
	if options.InsecureSkipTLS {
		body.InsecureSkipTls = &options.InsecureSkipTLS
	}
	return g.sandbox.toolbox().do(ctx, toolboxRequest{
		Method: http.MethodPost, Path: "/git/clone", Body: body, Timeout: gitRemoteTimeout(options.Timeout),
	})
}

// Pull pulls from the named or configured remote, with a default 30-minute total deadline.
// It is fast-forward only: when the histories have diverged it fails instead of merging.
func (g *Git) Pull(ctx context.Context, path string, opts *GitCredentialOptions) error {
	options := GitCredentialOptions{}
	if opts != nil {
		options = *opts
	}
	body, err := gitCredentials(options)
	if err != nil {
		return err
	}
	body.Path = &path
	return g.sandbox.toolbox().do(ctx, toolboxRequest{
		Method: http.MethodPost, Path: "/git/pull", Body: body, Timeout: gitRemoteTimeout(options.Timeout),
	})
}

// Push pushes to the named or configured remote, with a default 30-minute total deadline.
func (g *Git) Push(ctx context.Context, path string, opts *GitPushOptions) error {
	options := GitPushOptions{}
	if opts != nil {
		options = *opts
	}
	body, err := gitCredentials(options.GitCredentialOptions)
	if err != nil {
		return err
	}
	body.Path = &path
	if options.SetUpstream {
		body.SetUpstream = &options.SetUpstream
	}
	return g.sandbox.toolbox().do(ctx, toolboxRequest{
		Method: http.MethodPost, Path: "/git/push", Body: body, Timeout: gitRemoteTimeout(options.Timeout),
	})
}

func gitCredentials(options GitCredentialOptions) (wire.RepoRequest, error) {
	if options.Timeout < 0 && options.Timeout != NoTimeout {
		return wire.RepoRequest{}, badRequest("Timeout must be non-negative or NoTimeout")
	}
	return wire.RepoRequest{
		Username: gitOptional(options.Username), Password: gitOptional(options.Password),
		Branch: gitOptional(options.Branch), Remote: gitOptional(options.Remote),
	}, nil
}

func gitRemoteTimeout(timeout time.Duration) time.Duration {
	if timeout == 0 {
		return 30 * time.Minute
	}
	if boundedTimeout(timeout) == 0 {
		return NoTimeout
	}
	// Remote deadlines use the same upward millisecond rounding as TypeScript.
	return time.Duration(wireMilliseconds(timeout)) * time.Millisecond
}
