// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type sandboxCreateFlags struct {
	name           string
	image          string
	snapshot       string
	cpu            float64
	cores          int32
	memory         int32
	disk           int32
	cpuMax         float64
	memoryMax      int32
	diskMax        int32
	cpuArch        string
	cpuType        string
	idempotencyKey string
	user           string
	env            []string
	labels         []string
	ports          []string
	volumes        []string
	secrets        []string
	persistent     bool
	wakeOnRequest  bool
	spot           bool
	kvm            bool
	allowDomains   []string
	passthrough    []string
	allowCIDRs     []string
	blockAll       bool
	proxyURL       string
	proxySecret    string
	lifecycleTTL   secondsFlag
	onLifecycleTTL string
	idleTimeout    secondsFlag
	onIdleTimeout  string
	wait           secondsFlag
	createTTL      secondsFlag
	reservation    string
	autoRenew      bool
	macModel       string
	macResolution  string
	caCertFiles    []string
	gpuTypes       []string
	gpuCount       int32
}

// One create command per API create surface, mirroring the SDKs 1:1.
// Each command registers only the flags its request type supports.
//
//	sandbox create                       POST /sandboxes                   CreateSandboxRequest
//	sandbox create-from-snapshot         POST /sandboxes/from-snapshot     CreateSandboxFromSnapshotRequest
//	sandbox create-macos                 POST /sandboxes/macos             CreateMacosSandboxRequest
//	sandbox create-windows               POST /sandboxes/windows           CreateWindowsSandboxRequest
//	sandbox create-gpu                   POST /sandboxes/gpu               CreateGpuSandboxRequest
type createSurface struct {
	use, short, long, path string
	// snapshot: the positional argument is a memory snapshot (no --image).
	snapshot bool
	// gpu: the GPU create; the positional argument is the image (no
	// --image), with --gpu-type and --gpu-count.
	gpu bool
	// windows: the Windows create, sized with the Linux flags.
	windows bool
	// imageOptional: --image may be omitted; the server boots the platform
	// default image (Linux only).
	imageOptional bool
	// flag groups; macos is the macOS set: sizes, env, persistent, the reservation
	// selectors and the stop|delete lifecycle actions.
	resources, burst, cpuConstraints, user, volumes, secrets, spot, kvm, networkPolicy, macos bool
	decode                                                                                    func(cmd *cobra.Command, a *app.App, flags sandboxCreateFlags, body input.Body, headers http.Header) error
	// keys checks the body's keys against the request type, before the
	// lifecycle check reads them.
	keys func(input.Body) error
}

// positionalArg names the surface's one positional argument, or "" when it
// takes none.
func (sf createSurface) positionalArg() string {
	switch {
	case sf.snapshot:
		return "<snapshot-name-or-snap_id>"
	case sf.gpu:
		return "<image>"
	}
	return ""
}

func newSandboxCreateCommand() *cobra.Command {
	return newCreateSurfaceCommand(createSurface{
		use: "create", short: "Create a sandbox from an image",
		long: "Create a Linux sandbox from an image (POST /sandboxes). The SDK twin is create([image], …).\nWithout --image the sandbox boots the platform default image, where the deployment has one: otherwise the create fails with DEFAULT_IMAGE_NOT_CONFIGURED, so register an image first (daytona image create NAME --ref REGISTRY_REF) and pass --image.\nUse --persistent for stop/start, pause/resume and fork: disk survives stop/start; memory and processes survive pause/resume. Attached volumes prevent pause and fork, not persistent creation. Unless a per-create policy or project lifecycle default overrides it, the platform lifecycle pauses a persistent sandbox after 300s instead of deleting it.\nUse --kvm for nested virtualization (/dev/kvm inside the sandbox, for an Android emulator or a nested hypervisor); the organization needs kvm sandboxes enabled (otherwise 403 FEATURE_NOT_ENABLED), and a kvm sandbox cannot be persistent or have volumes, project secrets, a desktop or a network policy.\nExamples:\n  daytona sandbox create\n  daytona sandbox create --persistent\n  daytona sandbox create --kvm\n  daytona sandbox create --image py312 --name example-user --server-wait 60s --create-timeout 1h\n  daytona sandbox create --image py312 --lifecycle-timeout 2h --on-lifecycle-timeout delete",
		path: "/sandboxes", imageOptional: true, resources: true, burst: true, cpuConstraints: true, user: true, volumes: true, secrets: true, spot: true, kvm: true, networkPolicy: true,
		decode: decodeAndCreate[gen.CreateSandboxRequest],
		keys:   input.CheckKeysFor[gen.CreateSandboxRequest],
	})
}

func newSandboxCreateFromSnapshotCommand() *cobra.Command {
	return newCreateSurfaceCommand(createSurface{
		use: "create-from-snapshot <snapshot-name-or-snap_id>", short: "Create a sandbox from a snapshot",
		long: "Create a Linux sandbox from a snapshot (POST /sandboxes/from-snapshot). The SDK twin is create_from_snapshot(snapshot, …).\nResources come from the snapshot; only name, labels, ports, lifecycle, server-wait and create-timeout apply.\nExample:\n  daytona sandbox create-from-snapshot after-setup --name resumed",
		path: "/sandboxes/from-snapshot", snapshot: true,
		decode: decodeAndCreate[gen.CreateSandboxFromSnapshotRequest],
		keys:   input.CheckKeysFor[gen.CreateSandboxFromSnapshotRequest],
	})
}

// addCreateTimeoutFlag registers --create-timeout, sent as
// create_timeout_seconds only when given, and its earlier name --create-ttl
// (hidden) on the same value.
func addCreateTimeoutFlag(f *pflag.FlagSet, target *secondsFlag, what string) {
	target.keywords = map[string]int64{"max": -1}
	usage := "how long " + what + " may take to be placed and reach running before the create ends failed (Go duration; max = the deployment's maximum); server default the organization's default queue timeout when one is set, otherwise one day. " +
		"A short value (for example 30s) is the fail-fast opt-out: a create not placed in time fails with queue_timed_out (exit code 8)"
	addSecondsFlag(f, target, "create-timeout", "", usage)
	addSecondsFlag(f, target, "create-ttl", "", usage)
	_ = f.MarkHidden("create-ttl")
}

// setCreateTimeout puts --create-timeout (or --create-ttl) into body.
func setCreateTimeout(body input.Body, f *pflag.FlagSet, target secondsFlag) error {
	timeout, ttl := f.Changed("create-timeout"), f.Changed("create-ttl")
	if timeout && ttl {
		return cerr.Usage("--create-ttl is the earlier name of --create-timeout; pass only one")
	}
	if timeout || ttl {
		body.Set("create_timeout_seconds", target.seconds)
	}
	return nil
}

func decodeAndCreate[T any](cmd *cobra.Command, a *app.App, flags sandboxCreateFlags, body input.Body, headers http.Header) error {
	req, err := workload.DecodeBody[T](body)
	if err != nil {
		return err
	}
	return postCreate(cmd, a, req, headers)
}

func postCreate(cmd *cobra.Command, a *app.App, req any, headers http.Header) error {
	path := cmd.Annotations["path"]
	home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
	if err != nil {
		return err
	}
	var created api.Raw[gen.SandboxCreateOperation]
	var retryTime time.Duration
	attempt := func() error {
		return home.DoWithHeaders(cmd.Context(), http.MethodPost, path, nil, headers, req, &created)
	}
	if path == "/sandboxes" && !a.Globals.NoWait {
		timeout, parseErr := workload.ParseTimeout(a.Globals.Timeout)
		if parseErr != nil {
			return parseErr
		}
		remaining, retryErr := home.RetryCapacity(cmd.Context(), timeout, attempt)
		err = retryErr
		retryTime = timeout - remaining
	} else {
		err = attempt()
	}
	if err != nil {
		return withRetryKeyHint(err, headers.Get("Idempotency-Key"))
	}
	return printCreatedSandbox(cmd, a, home, retryTime, created)
}

func newCreateSurfaceCommand(sf createSurface) *cobra.Command {
	flags := &sandboxCreateFlags{}
	// Snapshot surfaces take the snapshot as their one positional argument
	// and the GPU surface the image; the other image surfaces take none (the
	// image is --image). Cobra enforces the count before RunE, so args[0]
	// below is always present.
	args := cobra.NoArgs
	if positional := sf.positionalArg(); positional != "" {
		args = func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return cerr.Usage("expected exactly one %s argument, got %d", positional, len(args))
			}
			return nil
		}
	}
	cmd := &cobra.Command{
		Use:         sf.use,
		Short:       sf.short,
		Long:        sf.long,
		Args:        args,
		Annotations: map[string]string{"path": sf.path},
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			switch {
			case sf.snapshot:
				flags.snapshot = args[0]
			case sf.gpu:
				flags.image = args[0]
			}
			body, err := buildSandboxCreateBody(cmd, a, *flags, sf)
			if err != nil {
				return err
			}
			if err := sf.keys(body); err != nil {
				return err
			}
			if err := validateLifecycleBody(sf, body); err != nil {
				return err
			}
			headers, err := sandboxCreateHeaders(*flags, cmd, a.Globals.Region, body)
			if err != nil {
				return err
			}
			return sf.decode(cmd, a, *flags, body, headers)
		},
	}
	if sf.imageOptional {
		cmd.Flags().StringVar(&flags.image, "image", "", "image name or img_… id (default: the platform default image, where the deployment has one)")
	} else if !sf.snapshot && !sf.gpu {
		cmd.Flags().StringVar(&flags.image, "image", "", "image name or img_… id (required)")
	}
	f := cmd.Flags()
	if sf.gpu {
		gpuCreateFlags(f, flags)
	}
	if !sf.macos && !sf.windows && !sf.gpu {
		f.BoolVar(&flags.wakeOnRequest, "wake-on-request", false, "start or resume on authenticated toolbox, SSH and private-preview requests (persistent Linux only; snapshots inherit persistence)")
	}
	f.StringVar(&flags.name, "name", "", "sandbox name")
	f.StringVar(&flags.idempotencyKey, "idempotency-key", "", "idempotency key")
	f.StringArrayVar(&flags.labels, "label", nil, "label KEY=VALUE (repeatable)")
	f.StringArrayVar(&flags.ports, "port", nil, "platform port mapping as PORT or PORT/PROTO (repeatable); not a preview URL (see: daytona sandbox port expose)")
	addSecondsFlag(f, &flags.lifecycleTTL, "lifecycle-timeout", "", "wall-clock lifetime (Go duration, e.g. 2h) until --on-lifecycle-timeout fires; re-arms on every start")
	flags.idleTimeout.min = minIdleSeconds
	addSecondsFlag(f, &flags.idleTimeout, "idle-timeout", "", "idle time (Go duration, at least 1m) until --on-idle-timeout fires")
	switch {
	case sf.macos:
		macosCreateLifecycleFlags(f, flags)
	case sf.windows:
		windowsCreateLifecycleFlags(f, flags)
	case sf.gpu:
		gpuCreateLifecycleFlags(f, flags)
	default:
		f.StringVar(&flags.onLifecycleTTL, "on-lifecycle-timeout", "", "action when --lifecycle-timeout elapses: delete, or stop/pause on persistent Linux")
		f.StringVar(&flags.onIdleTimeout, "on-idle-timeout", "", "action when --idle-timeout elapses: delete, or stop/pause on persistent Linux")
		flagPlaceholder(f, "on-lifecycle-timeout", "ACTION")
		flagPlaceholder(f, "on-idle-timeout", "ACTION")
	}
	flags.wait.allowZero = true
	addSecondsFlag(f, &flags.wait, "server-wait", "", "how long the server holds the create response for the sandbox to reach running (Go duration; 0s answers at once; server default 3s); the CLI still waits for running unless --no-wait")
	addCreateTimeoutFlag(f, &flags.createTTL, "the sandbox")
	if sf.macos {
		macosCreateFlags(f, flags)
	} else if sf.windows {
		f.BoolVar(&flags.persistent, "persistent", false, "keep the disk across stop/start; required for stop, start and the stop and pause lifecycle actions")
	} else if !sf.snapshot && !sf.gpu {
		f.BoolVar(&flags.persistent, "persistent", false, "keep disk across stop/start and memory/processes across pause/resume; required for Linux stop/start, pause/resume and fork; volumes prevent pause and fork; platform lifecycle pauses after 300s unless a per-create policy or project lifecycle default overrides it")
	}
	if sf.resources {
		f.Float64Var(&flags.cpu, "cpu", 0, "guaranteed CPU in cores (1 core = 2 vCPUs)")
		f.Int32Var(&flags.memory, "memory", 0, "memory in MiB")
		f.Int32Var(&flags.disk, "disk", 0, "scratch disk in MiB")
		envUsage := "environment variable KEY=VALUE (repeatable); any code in the sandbox can read it, so pass HTTPS API credentials with --secret"
		if sf.gpu {
			envUsage += " (--gpu-type gb10 takes neither yet)"
		}
		f.StringArrayVar(&flags.env, "env", nil, envUsage)
	}
	if sf.burst {
		f.Float64Var(&flags.cpuMax, "cpu-max", 0, "CPU limit in cores, a multiple of 0.5 (boot shape and CPU ceiling); equal to --cpu for a fixed shape")
		f.Int32Var(&flags.memoryMax, "memory-max", 0, "memory limit in MiB; equal to --memory for a fixed shape")
		f.Int32Var(&flags.diskMax, "disk-max", 0, "scratch disk limit in MiB; equal to --disk for a fixed shape")
	}
	if sf.cpuConstraints {
		f.StringVar(&flags.cpuArch, "cpu-arch", "", "CPU architecture constraint")
		f.StringVar(&flags.cpuType, "cpu-type", "", "CPU type constraint")
	}
	if sf.user {
		f.StringVar(&flags.user, "user", "", "default sandbox OS user")
	}
	switch {
	case sf.volumes && sf.gpu:
		f.StringArrayVar(&flags.volumes, "volume", nil, "bucket volume mount VOLUME:MOUNT_PATH[:SUBPATH][:ro] (repeatable; a GPU sandbox mounts bucket volumes only). A third segment ro is always read as the read-only flag, never a subpath")
	case sf.volumes && sf.macos:
		f.StringArrayVar(&flags.volumes, "volume", nil, "disk volume mount VOLUME:MOUNT_PATH[:SUBPATH] (repeatable; read-write, a macOS sandbox cannot mount a volume read-only)")
	case sf.volumes:
		f.StringArrayVar(&flags.volumes, "volume", nil, "volume mount VOLUME:MOUNT_PATH[:SUBPATH][:ro] (repeatable; a trailing :ro asks for a read-only mount, which only bucket volumes support). A third segment ro is always read as the read-only flag, never a subpath; a subpath named ro needs VOLUME:MOUNT_PATH:ro:ro, or --file for read-write. There is no :rw")
	}
	if sf.secrets {
		f.StringArrayVar(&flags.secrets, "secret", nil, "secret name to attach (repeatable)")
	}
	if sf.spot {
		f.BoolVar(&flags.spot, "spot", false, "use the spot tier")
	}
	if sf.kvm {
		f.BoolVar(&flags.kvm, "kvm", false, "nested virtualization: the sandbox boots with /dev/kvm and can run virtual machines (needs kvm sandboxes enabled for the organization; not with --persistent, --volume, --secret, a desktop or a network policy)")
	}
	if sf.networkPolicy {
		f.StringArrayVar(&flags.allowDomains, "allow-domain", nil, "network policy: allowed hostname or *.wildcard (repeatable; implies --block-all)")
		f.StringArrayVar(&flags.allowCIDRs, "allow-cidr", nil, "network policy: allowed IPv4 address or CIDR, any port (repeatable; needs --block-all or --allow-domain)")
		f.BoolVar(&flags.blockAll, "block-all", false, "network policy: deny all egress not explicitly allowed")
		// The API refuses passthrough domains and an outbound proxy on every Windows sandbox.
		if !sf.windows {
			f.StringArrayVar(&flags.passthrough, passthroughDomainFlag, nil, passthroughDomainUsage("network policy: "))
			addOutboundProxyFlags(f, &flags.proxyURL, &flags.proxySecret, "network policy: ")
		}
	}
	addRegionFlag(cmd, "region to create the sandbox in (default: the project's, then the organization's, then earth)")
	addFileFlag(cmd, "")
	addWaitFlags(cmd)
	return cmd
}
