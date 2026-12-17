// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/daytona/clients/cli/internal/config"
)

// SSHInvocation is what `sandbox ssh` execs: the argv for OpenSSH plus a
// temporary ssh_config that carries the short-lived sandbox access token in
// the username, keeping it out of the process list. Call Cleanup when ssh exits.
type SSHInvocation struct {
	Args       []string
	ConfigPath string
}

// SSHTarget is the gateway identity used for a credential-bearing SSH login.
type SSHTarget struct {
	Host, SandboxID, Credential string
	Port                        int
}

// SSHCommand separates local OpenSSH options from the remote command argv.
type SSHCommand struct {
	Options, Args []string
}

// Cleanup removes the temporary config file.
func (i SSHInvocation) Cleanup() {
	if i.ConfigPath != "" {
		_ = os.Remove(i.ConfigPath)
	}
}

// BuildSSHInvocation prepares an OpenSSH call to the sandbox's SSH gateway.
// The gateway protocol carries a short-lived sandbox access token in the
// username (`<sandbox_id>#<access_token>`); on the command line that username is
// readable by every local user via `ps`. So the CLI writes it as `User` in a
// 0600 temp ssh_config selected with -F and passes only a host alias in argv.
// Command.Options (the user's own ssh flags) come first so they may override.
func BuildSSHInvocation(target SSHTarget, command SSHCommand) (SSHInvocation, error) {
	dir, err := config.Dir(os.Getenv)
	if err != nil {
		return SSHInvocation{}, err
	}
	return buildSSHInvocation(dir, target, command)
}

// The private directory argument lets parallel tests isolate persistent state
// without changing the process environment.
func buildSSHInvocation(configDir string, target SSHTarget, command SSHCommand) (SSHInvocation, error) {
	if err := ValidateSSHGateway(target.Host, target.Port, target.SandboxID); err != nil {
		return SSHInvocation{}, err
	}
	if !isSSHUserPart(target.Credential) {
		return SSHInvocation{}, errUnsafeSSHUser
	}
	// The host was validated as received, so only ASCII reaches the
	// lower-casing (strings.ToLower maps some non-ASCII letters, such as
	// U+212A KELVIN SIGN, to ASCII ones). The lower-cased value is written as
	// HostName and keyed in the known-hosts database, so OpenSSH dials the
	// host whose pin it consults.
	host, port := strings.ToLower(target.Host), target.Port
	sandboxID, credential := target.SandboxID, target.Credential
	knownHosts, err := sshKnownHosts(configDir, host, port)
	if err != nil {
		return SSHInvocation{}, err
	}
	f, err := os.CreateTemp("", "daytona-ssh-*.conf")
	if err != nil {
		return SSHInvocation{}, fmt.Errorf("create ssh config: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return SSHInvocation{}, err
	}
	// TOFU: accept-new trusts the initial connection (which can be intercepted),
	// then refuses changed keys. Pin the actual gateway host and port, not the
	// shared daytona-sandbox alias or credential. Neither user nor system host
	// databases participate. Explicit user ssh options may still override this.
	path := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "%", "%%").Replace(knownHosts)
	cfg := fmt.Sprintf("Host daytona-sandbox\n\tHostName %s\n\tPort %d\n\tUser \"%s#%s\"\n\tStrictHostKeyChecking accept-new\n\tUserKnownHostsFile \"%s\"\n\tGlobalKnownHostsFile none\n", host, port, sandboxID, credential, path)
	if _, err := f.WriteString(cfg); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return SSHInvocation{}, fmt.Errorf("write ssh config: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return SSHInvocation{}, err
	}
	args := []string{"-F", f.Name()}
	args = append(args, command.Options...)
	args = append(args, "daytona-sandbox")
	args = append(args, command.Args...)
	return SSHInvocation{Args: args, ConfigPath: f.Name()}, nil
}

var errUnsafeSSHUser = errors.New("ssh username contains unsafe config characters")

// ValidateSSHGateway checks the gateway host and port and the sandbox id part
// of the username as BuildSSHInvocation does, so a caller can refuse them
// before it mints the access token that completes the username.
func ValidateSSHGateway(host string, port int, sandboxID string) error {
	if !isBareHost(host) {
		return errors.New("invalid ssh gateway host")
	}
	if port < 1 || port > 65535 {
		return errors.New("invalid ssh gateway port")
	}
	if !isSSHUserPart(sandboxID) {
		return errUnsafeSSHUser
	}
	return nil
}

// isBareHost reports whether host is an IP literal (IPv6 without brackets or
// zone) or a bare DNS name: dot-separated labels of ASCII letters, digits and
// inner hyphens, at most 253 bytes, whose last label is not numeric (a dotted
// number is judged only as an IP literal). No trailing dot, port, user, path
// or other character reaches the ssh_config line, where OpenSSH would read
// it as part of the option or expand it.
func isBareHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	if isNumericLabel(labels[len(labels)-1]) {
		return false
	}
	for _, label := range labels {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; !isASCIIAlnum(c) && c != '-' {
				return false
			}
		}
	}
	return true
}

// isNumericLabel reports whether label reads as a number to inet_aton:
// decimal digits, or 0x and hexadecimal digits.
func isNumericLabel(label string) bool {
	digits, hex := label, false
	if rest, ok := strings.CutPrefix(label, "0x"); ok {
		digits, hex = rest, true
	} else if rest, ok := strings.CutPrefix(label, "0X"); ok {
		digits, hex = rest, true
	}
	if label == "" || (!hex && digits == "") {
		return false
	}
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if !('0' <= c && c <= '9') && !(hex && ('a' <= c && c <= 'f' || 'A' <= c && c <= 'F')) {
			return false
		}
	}
	return true
}

// isSSHUserPart reports whether value holds only the characters the API
// issues in sandbox ids and access tokens (letters, digits, `.`, `_`, `-`).
// OpenSSH expands `%` tokens and `${VAR}` in User, even inside quotes, and
// `#` separates the two parts.
func isSSHUserPart(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if c := value[i]; !isASCIIAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func sshKnownHosts(configDir, host string, port int) (string, error) {
	dir, err := filepath.Abs(filepath.Join(configDir, "ssh"))
	if err != nil {
		return "", fmt.Errorf("resolve ssh state directory: %w", err)
	}
	// OpenSSH expands ${ENV} even inside quotes; never let a directory setting
	// redirect the trust database through environment-variable expansion.
	if strings.Contains(dir, "${") || strings.ContainsFunc(dir, unicode.IsControl) {
		return "", fmt.Errorf("ssh state directory contains unsafe config characters")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create ssh state directory: %w", err)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("stat ssh state directory: %w", err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("ssh state directory must be a directory, not a symlink")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("protect ssh state directory: %w", err)
	}
	gateway := net.JoinHostPort(host, strconv.Itoa(port))
	path := filepath.Join(dir, fmt.Sprintf("known_hosts-%x", sha256.Sum256([]byte(gateway))))
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("ssh known-hosts database must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat ssh known-hosts database: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("open ssh known-hosts database: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("protect ssh known-hosts database: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close ssh known-hosts database: %w", err)
	}
	return path, nil
}

func ValidateSignalName(value string) (string, error) {
	signal := strings.ToUpper(strings.TrimSpace(value))
	if signal == "" {
		return "", fmt.Errorf("signal is required")
	}
	if strings.HasPrefix(signal, "SIG") {
		return "", fmt.Errorf("use bare signal names like TERM or KILL, not %s", signal)
	}
	switch signal {
	case "TERM", "KILL", "INT", "HUP", "QUIT", "USR1", "USR2":
		return signal, nil
	default:
		return "", fmt.Errorf("unsupported signal %q", value)
	}
}
