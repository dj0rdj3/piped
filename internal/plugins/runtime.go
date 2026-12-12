package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"

	"piped/internal/problem"
	"piped/internal/secrets"
	"piped/internal/store"
)

type Config struct {
	CAFile          string
	Notify          func(context.Context, store.NotificationTarget, string, string) error
	DataDirectory   string
	Store           Repository
	Vault           *secrets.Vault
	Directory       string
	Approvals       map[string]string
	OfficialUpdates map[string][]byte
	Authorize       func(context.Context, store.Actor, string) error
	Dispatch        func(context.Context, store.Actor, string, json.RawMessage) (any, error)
}

type Manager struct {
	notificationSlots  chan struct{}
	runtimeID          string
	mu                 sync.Mutex
	entries            []*entry
	httpClient         *http.Client
	insecureHTTPClient *http.Client
	lookupIP           func(context.Context, string) ([]netip.Addr, error)
	runtime            wazero.Runtime
	config             Config
	ctx                context.Context
	cancel             context.CancelFunc
	started            bool
	closed             bool
	workers            sync.WaitGroup
	slots              chan struct{}
}

type Request struct {
	API    int             `json:"api"`
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
}

type Result struct {
	Data  map[string]json.RawMessage `json:"data"`
	Error string                     `json:"error,omitempty"`
}

func New(ctx context.Context, config Config) (*Manager, error) {
	if config.Store != nil && config.Vault != nil {
		if err := config.Store.VerifyVault(ctx, config.Vault); err != nil {
			return nil, err
		}
	}
	roots, err := trustedRoots(config.CAFile)
	if err != nil {
		return nil, err
	}
	packages, err := loadPackages(config.Directory, config.Approvals, config.OfficialUpdates)
	if err != nil {
		return nil, err
	}
	if config.Authorize == nil {
		return nil, errors.New("plugin authorization is required")
	}
	lifetime, cancel := context.WithCancel(ctx)
	m := &Manager{
		notificationSlots:  make(chan struct{}, 4),
		runtimeID:          reportID(),
		httpClient:         httpClient(false),
		insecureHTTPClient: httpClient(true),
		lookupIP:           systemLookup,
		config:             config,
		ctx:                lifetime,
		cancel:             cancel,
		slots:              make(chan struct{}, 4),
	}
	m.httpClient.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	// Interpreter mode avoids executable mappings and bounds the platform surface.
	// No files, environment, sockets or host process functions are supplied.
	m.runtime = wazero.NewRuntimeWithConfig(lifetime, wazero.NewRuntimeConfigInterpreter().WithDebugInfoEnabled(false).WithMemoryLimitPages(1024).WithCloseOnContextDone(true))
	if err := m.initialize(lifetime, packages); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func (m *Manager) initialize(lifetime context.Context, packages []*Package) error {
	if _, err := wasi_snapshot_preview1.Instantiate(lifetime, m.runtime); err != nil {
		return err
	}
	host := m.runtime.NewHostModuleBuilder("piped_v1")
	host.NewFunctionBuilder().WithFunc(m.hostCall).Export("call")
	host.NewFunctionBuilder().WithFunc(m.fileIO).Export("file_io")
	if _, err := host.Instantiate(lifetime); err != nil {
		return err
	}
	for _, p := range packages {
		e := newEntry(p)
		m.entries = append(m.entries, e)
		if err := m.openStorage(e); err != nil {
			return errors.New("plugin storage could not be initialized; check PIPED_PLUGIN_DATA_DIRECTORY, private files and quotas")
		}
		if !p.Enabled || p.Manifest.Backend == "" {
			continue
		}
		compileCtx, stop := context.WithTimeout(lifetime, 5*time.Second)
		bounded, boundErr := boundModule(p.files[p.Manifest.Backend])
		if boundErr != nil {
			stop()
			return boundErr
		}
		compileCtx = experimental.WithFunctionListenerFactory(compileCtx, callBudget{})
		var err error
		e.compiled, err = m.runtime.CompileModule(compileCtx, bounded)
		stop()
		if err != nil {
			return errors.New("approved plugin backend could not be compiled")
		}
		start := e.compiled.ExportedFunctions()["_start"]
		if start == nil || len(start.ParamTypes())+len(start.ResultTypes()) != 0 || len(e.compiled.ImportedMemories()) != 0 {
			return errors.New("plugin backend must export a WASI _start function without shared memory")
		}
		for _, fn := range e.compiled.ImportedFunctions() {
			module, name, _ := fn.Import()
			if module != wasi_snapshot_preview1.ModuleName && !(module == "piped_v1" && (name == "call" || name == "file_io")) {
				return errors.New("plugin backend imports an unsupported capability")
			}
		}
	}
	if err := m.loadConfigurations(lifetime); err != nil {
		return err
	}
	for _, e := range m.entries {
		if !e.Enabled || m.config.Store == nil {
			continue
		}
		verification := map[string]bool{}
		for _, connection := range e.Manifest.Connections {
			verification[connection.ID] = !connection.InsecureSkipVerify
		}
		if err := m.config.Store.InheritPluginConnectionTrust(lifetime, e.id(), verification); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.cancel()
	m.mu.Unlock()
	m.workers.Wait()
	for _, e := range m.entries {
		if e.storage != nil {
			_ = e.storage.Close()
		}
	}
	_ = m.runtime.Close(context.Background())
}

func (m *Manager) List(ctx context.Context, actor store.Actor) ([]Package, error) {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsRead); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	result := []Package{}
	for _, e := range m.entries {
		if e.ConfigurationID != "" {
			continue
		}
		p := e.publicCopy()
		if p.Manifest.Configurations && e.compiled != nil {
			p.Enabled, p.State = true, "enabled"
		}
		result = append(result, p)
	}
	return result, nil
}

func (m *Manager) find(id string) *entry {
	for _, e := range m.entries {
		if e.id() == id {
			return e
		}
	}
	return nil
}

func (m *Manager) Document(ctx context.Context, actor store.Actor, id, viewID, componentID string) ([]byte, error) {
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsRead); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.find(id)
	if e == nil || !e.Enabled || e.defaultRemoved || m.closed {
		return nil, problem.New(problem.Missing, "plugin view not found")
	}
	for _, view := range e.Manifest.Views {
		if view.ID != viewID {
			continue
		}
		for _, c := range view.Components {
			if c.ID == componentID && c.Type == "custom" {
				return bytes.Clone(e.files[c.Document]), nil
			}
		}
	}
	return nil, problem.New(problem.Missing, "plugin view not found")
}

type invocationKey struct{}
type invocation struct {
	preview           bool
	connectionTest    bool
	connectionSecrets map[string][]byte
	connectionTrust   map[string]bool
	streams           map[uint32]*fileStream
	staging           *fileStream
	nextHandle        uint32
	fileCalls         uint32
	fileBytes         int64
	fileBuffer        []byte
	entry             *entry
	actor             store.Actor
	calls             int
	depth             int
}

// Guest operand/local stacks are outside linear memory. Bound active guest
// frames as well as each function's size before the interpreter grows them.
// Listeners are shared across modules, so counters belong to the invocation.
type callBudget struct{}

func (callBudget) NewFunctionListener(api.FunctionDefinition) experimental.FunctionListener {
	return callBudget{}
}

func (callBudget) Before(ctx context.Context, _ api.Module, _ api.FunctionDefinition, _ []uint64, _ experimental.StackIterator) {
	call, ok := ctx.Value(invocationKey{}).(*invocation)
	if !ok || call.depth >= 512 {
		panic(errors.New("plugin call stack limit exceeded"))
	}
	call.depth++
}

func (callBudget) After(ctx context.Context, _ api.Module, _ api.FunctionDefinition, _ []uint64) {
	ctx.Value(invocationKey{}).(*invocation).depth--
}

func (callBudget) Abort(context.Context, api.Module, api.FunctionDefinition, error) {
	// A trapped invocation is discarded; its counter is never reused.
}

func (m *Manager) Invoke(ctx context.Context, actor store.Actor, id, action string, input json.RawMessage) (result Result, resultErr error) {
	return m.invoke(ctx, actor, id, action, input, nil)
}

func (m *Manager) invoke(ctx context.Context, actor store.Actor, id, action string, input json.RawMessage, connectionSnapshot *store.PluginConnectionSnapshot) (result Result, resultErr error) {
	if len(input) > MaxInput || !json.Valid(input) || len(bytes.TrimSpace(input)) == 0 || bytes.TrimSpace(input)[0] != '{' {
		return Result{}, problem.New(problem.Invalid, "plugin input must be a JSON object of at most 64 KiB")
	}
	if actor.Schedule().Configuration != "" && actor.Schedule().Action != action {
		return Result{}, store.ErrForbidden
	}
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsInvoke); err != nil {
		return Result{}, err
	}
	m.mu.Lock()
	e := m.find(id)
	if actor.Schedule().Configuration != "" && (e == nil || e.optionsID(action) != actor.Schedule().Configuration) {
		m.mu.Unlock()
		return Result{}, store.ErrForbidden
	}
	if e == nil || !e.Enabled || e.defaultRemoved || m.closed || e.compiled == nil || actor.Schedule().Configuration != "" && actor.Schedule().Approval != e.approvalFingerprint() || !slices.Contains(e.Manifest.Actions, action) {
		m.mu.Unlock()
		return Result{}, problem.New(problem.Missing, "plugin action is unavailable")
	}
	connectionTest := action == e.Manifest.ConnectionTest
	preview := e.Manifest.previewAction(action)
	// Only dedicated test and preview entry points supply a private host snapshot.
	if (connectionTest || preview) != (connectionSnapshot != nil) {
		m.mu.Unlock()
		return Result{}, store.ErrForbidden
	}
	if (e.storage != nil || len(e.Manifest.Reports) > 0 || slices.Contains(e.Manifest.Capabilities, "schedule:write")) && e.active != 0 {
		m.mu.Unlock()
		return Result{}, problem.New(problem.Unavailable, "plugin execution is busy")
	}
	select {
	case m.slots <- struct{}{}:
	default:
		m.mu.Unlock()
		return Result{}, problem.New(problem.Unavailable, "plugin execution is busy")
	}
	e.active++
	m.workers.Add(1)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		e.active--
		m.mu.Unlock()
		<-m.slots
		m.workers.Done()
	}()
	var connectionSecrets map[string][]byte
	var connectionTrust map[string]bool
	if connectionSnapshot != nil {
		connectionSecrets = connectionSnapshot.Secrets
		connectionTrust = connectionSnapshot.VerifyCertificates
	}
	if !connectionTest && !preview && slices.Contains(e.Manifest.Reports, action) {
		if m.config.Store == nil {
			return Result{}, store.ErrForbidden
		}
		attempt := reportID()
		target, err := m.config.Store.BeginPluginReport(ctx, actor, id, e.optionsID(action), e.approvalFingerprint(), action, m.runtimeID, attempt)
		if err != nil {
			return Result{}, err
		}
		labels := notificationContext{job: e.Manifest.Name, host: action}
		caller := ctx
		defer func() {
			if err := m.completeReport(e, action, attempt, target, resultErr != nil || result.Error != "", caller.Err() != nil || m.ctx.Err() != nil, labels); err != nil {
				resultErr = problem.New(problem.Unavailable, "plugin outcome could not be recorded; refresh status before retrying")
			}
		}()
		if _, declared := e.Manifest.ReportContext[action]; declared {
			labels = notificationContext{job: e.Manifest.ReportContext[action].Job, host: "Unconfigured endpoint"}
			if m.config.Vault == nil {
				return Result{}, store.ErrForbidden
			}
			snapshot, snapshotErr := m.config.Store.PluginConnectionSnapshot(ctx, actor, id, -1)
			err = snapshotErr
			connectionSecrets, connectionTrust = snapshot.Secrets, snapshot.VerifyCertificates
			if err != nil {
				return Result{}, err
			}
			defer clearConnectionValues(connectionSecrets)
			labels = m.notificationContext(e, action, connectionSecrets)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	stop := context.AfterFunc(m.ctx, cancel)
	defer func() { stop(); cancel() }()
	actor = actor.ForPlugin()
	call := &invocation{entry: e, actor: actor, connectionTest: connectionTest, preview: preview, connectionSecrets: connectionSecrets, connectionTrust: connectionTrust}
	defer call.closeStreams()
	ctx = context.WithValue(ctx, invocationKey{}, call)
	request, _ := json.Marshal(Request{API: 1, Action: action, Input: input})
	output := &boundedOutput{limit: MaxOutput}
	started := time.Now()
	module, runErr := m.runtime.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName("").WithStdin(bytes.NewReader(request)).WithStdout(output).WithStderr(io.Discard))
	code := "plugin_runtime_error"
	if module != nil {
		_ = module.Close(context.Background())
	}
	if runErr == nil && !output.exceeded {
		code = "plugin_protocol_error"
		runErr = decode(output.Bytes(), &result)
		if result.Data == nil || !textOK(result.Error, 512, true) {
			runErr = errors.New("invalid plugin result")
		}
	}
	if runErr != nil || output.exceeded {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			code = "plugin_action_timeout"
		case ctx.Err() != nil:
			code = "plugin_action_cancelled"
		case output.exceeded:
			code = "plugin_output_limit"
		}
		m.mu.Lock()
		e.failures++
		if e.failures >= 5 {
			e.Enabled = false
			e.State = "failed"
		}
		m.mu.Unlock()
		// One fixed diagnostic per failed action, bounded by quarantine. Never log
		// guest stderr, action input, secrets, file names or the underlying error.
		slog.Warn("plugin execution stopped", "plugin", e.Manifest.ID, "action", action, "code", code, "duration_ms", time.Since(started).Milliseconds(), "file_bytes", call.fileBytes)
		return Result{}, problem.NewCoded(problem.Unavailable, code, "plugin action failed or exceeded its limits")
	}
	if err := m.config.Authorize(ctx, actor, store.ScopePluginsInvoke); err != nil {
		return Result{}, err
	}
	return result, nil
}

type boundedOutput struct {
	bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		b.exceeded = true
		return 0, errors.New("plugin output limit exceeded")
	}
	return b.Buffer.Write(p)
}

// The guest supplies both buffers. Never retain a view into guest memory across
// an application call, and never trust a claimed response capacity for allocation.
func (m *Manager) hostCall(ctx context.Context, module api.Module, requestPtr, requestLen, responsePtr, responseLen uint32) uint32 {
	call, ok := ctx.Value(invocationKey{}).(*invocation)
	if !ok || requestLen > MaxInput || responseLen > MaxOutput || responseLen == 0 {
		return 0
	}
	call.calls++
	if call.calls > 32 {
		return 0
	}
	memory := module.Memory()
	if memory == nil {
		return 0
	}
	if _, ok := memory.Read(responsePtr, responseLen); !ok {
		// A malformed output buffer must not perform a write whose result can
		// never be delivered to the guest.
		return 0
	}
	data, ok := memory.Read(requestPtr, requestLen)
	if !ok {
		return 0
	}
	var request struct {
		Method string          `json:"method"`
		Input  json.RawMessage `json:"input"`
	}
	if decode(bytes.Clone(data), &request) != nil {
		return 0
	}
	capability := map[string]string{
		"actions.status":       "storage:read",
		"actions.configure":    "notifications:send",
		"notifications.list":   "notifications:send",
		"hosts.list":           "hosts:read",
		"hosts.match":          "hosts:read",
		"hosts.save":           "hosts:write",
		"hosts.delete":         "hosts:write",
		"hosts.reconcile":      "hosts:write",
		"credentials.list":     "credentials:read",
		"http.request":         "http:request",
		"http.batch":           "http:request",
		"dns.lookup":           "dns:lookup",
		"schedule.get":         "schedule:write",
		"schedule.set":         "schedule:write",
		"storage.list":         "storage:read",
		"storage.read":         "storage:read",
		"storage.write":        "storage:write",
		"storage.delete":       "storage:write",
		"storage.open-read":    "storage:read",
		"storage.close-read":   "storage:read",
		"storage.open-write":   "storage:write",
		"storage.abort-write":  "storage:write",
		"storage.commit-write": "storage:write",
		"secrets.read":         "secrets:read",
	}[request.Method]
	var result any
	var err error
	previewRead := slices.Contains([]string{"actions.status", "notifications.list", "hosts.list", "hosts.match", "credentials.list", "http.request", "http.batch", "dns.lookup", "schedule.get", "storage.list", "storage.read", "storage.open-read", "storage.close-read"}, request.Method)
	if call.connectionTest && request.Method != "http.request" || call.preview && !previewRead || capability == "" || !slices.Contains(call.entry.Manifest.Capabilities, capability) {
		err = errors.New("plugin capability denied")
	} else {
		switch {
		case strings.HasPrefix(request.Method, "actions.") || request.Method == "notifications.list":
			result, err = m.reportCall(ctx, call, request.Method, request.Input)
		case request.Method == "dns.lookup":
			result, err = m.lookupHosts(ctx, call, request.Input)
		case request.Method == "http.batch":
			result, err = m.httpBatch(ctx, call, request.Input)
		case request.Method == "http.request":
			result, err = m.httpRequest(ctx, call, request.Input)
		case request.Method == "hosts.reconcile":
			result, err = m.reconcileHosts(ctx, call, request.Input)
		case request.Method == "hosts.match":
			result, err = m.matchHosts(ctx, call, request.Input)
		case request.Method == "credentials.list":
			result, err = m.listCredentials(ctx, call, request.Input)
		case strings.HasPrefix(request.Method, "schedule."):
			result, err = m.scheduleCall(ctx, call, request.Method, request.Input)
		case request.Method == "secrets.read":
			if err = m.config.Authorize(ctx, call.actor, store.ScopePluginsSecrets); err == nil {
				var value []byte
				value, err = m.readSecret(ctx, call, request.Input)
				defer clear(value)
				result = value
			}
		case strings.HasPrefix(request.Method, "storage."):
			result, err = m.storageCall(ctx, call, request.Method, request.Input)
		case m.config.Dispatch == nil:
			err = errors.New("plugin capability denied")
		default:
			if err = m.config.Authorize(ctx, call.actor, capability); err == nil {
				result, err = m.config.Dispatch(ctx, call.actor, request.Method, request.Input)
			}
		}
	}
	response := struct {
		Data  any    `json:"data"`
		Error string `json:"error,omitempty"`
	}{Data: result}
	if err != nil {
		// Errors must not disclose SQL, connection information or secret values.
		response.Data = nil
		response.Error = "plugin operation denied or failed"
	}
	encoded, err := json.Marshal(response)
	if request.Method == "secrets.read" {
		defer clear(encoded)
	}
	if err != nil || len(encoded) > MaxOutput || len(encoded) > int(responseLen) {
		return 0
	}
	if !memory.Write(responsePtr, encoded) {
		return 0
	}
	return uint32(len(encoded)) // #nosec G115 -- The preceding checks bound responses to 256 KiB and guest capacity.
}
