package control

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/network"
	"github.com/hellodword/agents-misc/vm-test-mcp/internal/wire"
)

type schemaMap = map[string]any

// Constraints are added to the closed structural schema, then the same schema
// is compiled for request validation. Stateful resource policy stays in control.
func constrainSchema(t reflect.Type, schema schemaMap) {
	p := schema["properties"].(schemaMap)
	field := func(name string, values schemaMap) {
		current, ok := p[name].(schemaMap)
		if !ok {
			panic("schema field not found: " + t.Name() + "." + name)
		}
		for k, v := range values {
			current[k] = v
		}
	}
	rangeOf := func(name string, min, max int) { field(name, schemaMap{"minimum": min, "maximum": max}) }
	enum := func(name string, values ...string) { field(name, schemaMap{"enum": values}) }
	for name := range p {
		if name == "request_id" {
			field(name, schemaMap{"pattern": requestPattern.String(), "description": "Stable per-tool idempotency key. Reuse identical business arguments to reconcile the receipt. wait_seconds may change. New business parameters require a fresh key."})
		} else if strings.HasSuffix(name, "_id") {
			field(name, schemaMap{"pattern": wire.IDPattern.String()})
		}
	}
	if _, ok := p["wait_seconds"]; ok {
		rangeOf("wait_seconds", 0, 600)
		field("wait_seconds", schemaMap{"default": 600, "description": "Observation budget in seconds (0..600, default 600); 0 returns immediately with current state and wait.continue cursors."})
	}
	if _, ok := p["screen"]; ok {
		rangeOf("screen", 0, 63)
	}
	if _, ok := p["offset"]; ok {
		field("offset", schemaMap{"minimum": 0, "description": "Byte offset, independently maintained for each output stream."})
	}
	if _, ok := p["argv"]; ok {
		field("argv", schemaMap{"minItems": 1, "maxItems": 256, "items": schemaMap{"type": "string", "maxLength": 32768, "x-maxBytes": 32768, "pattern": "^[^\\x00]*$"}, "description": "Executable and exact arguments; no shell expansion. Use an explicit shell executable when needed."})
	}
	if _, ok := p["cwd"]; ok {
		field("cwd", schemaMap{"maxLength": 32768, "x-maxBytes": 32768, "pattern": "^(?:/|[A-Za-z]:[\\\\/])[^\\x00]*$", "description": "Absolute guest directory; omitted command_start cwd is the selected account home. node_exec inherits Guest Control defaults."})
	}
	if _, ok := p["env"]; ok {
		field("env", schemaMap{"propertyNames": schemaMap{"minLength": 1, "pattern": "^[^=\\x00]*$"}, "additionalProperties": schemaMap{"type": "string", "maxLength": 32768, "x-maxBytes": 32768, "pattern": "^[^\\x00]*$"}, "description": "Per-command overrides, without changing template settings; Windows names are case-insensitive."})
	}
	if _, ok := p["expected_exit_codes"]; ok {
		field("expected_exit_codes", schemaMap{"minItems": 1, "maxItems": 64, "uniqueItems": true, "items": schemaMap{"type": "integer", "minimum": 0, "maximum": 4294967295}, "default": []int{0}, "description": "Expected normal process exit codes. Signals, timeouts and unconfirmed exits have separate outcomes; the lab conclusion remains caller supplied."})
	}
	switch t {
	case reflect.TypeFor[WaitRequest]():
		field("targets", schemaMap{"minItems": 1, "maxItems": 64})
	case reflect.TypeFor[WaitTarget]():
		enum("kind", "lab", "nix_job", "command", "operation", "upload")
		field("id", schemaMap{"pattern": wire.IDPattern.String()})
		enum("condition", "ready", "started", "complete", "cleaned", "resources_released", "evidence_complete", "changed", "output", "input_delivered", "input_written")
		field("condition", schemaMap{"description": "ready/complete/changed/output on executions (cleaned on lab; resources_released/evidence_complete on nix_job); started/complete/changed/output/input_delivered/input_written on command; complete/changed on operation and upload."})
		enum("stream", "stdout", "stderr")
		field("stream", schemaMap{"description": "Output stream (stdout or stderr) when kind is command and condition is output."})
		field("sequence", schemaMap{"minimum": 0, "description": "Stdin packet sequence (>= 0) when condition is input_delivered or input_written."})
		field("seen_revision", schemaMap{"minimum": 0, "description": "Last observed revision from wait.continue; advances changed waits and suppresses already-observed attention states."})
	case reflect.TypeFor[ListRequest](), reflect.TypeFor[EventsRequest]():
		field("cursor", schemaMap{"minimum": 0})
		rangeOf("limit", 0, 200)
		field("limit", schemaMap{"default": 50, "description": "0 or omission uses 50."})
	case reflect.TypeFor[TaskListRequest]():
		enum("phase", "active", "all", "queued", "preparing", "running", "ended")
		field("phase", schemaMap{"default": "active"})
		field("cursor", schemaMap{"pattern": "^[0-9]+$", "description": "Stable sequence cursor from next_cursor; omit for a new scan."})
		rangeOf("limit", 0, 200)
		field("limit", schemaMap{"default": 50})
	case reflect.TypeFor[LogRequest](), reflect.TypeFor[ReadRequest]():
		rangeOf("limit", 0, 65536)
		field("limit", schemaMap{"default": 65536, "description": "0 or omission uses 65536 bytes; maximum 65536 bytes."})
		if t == reflect.TypeFor[ReadRequest]() {
			enum("stream", "stdout", "stderr")
		}
	case reflect.TypeFor[ObserveRequest]():
		rangeOf("seconds", 0, 240)
		field("seconds", schemaMap{"default": 30, "description": "0 or omission uses a 30-second window."})
	case reflect.TypeFor[FinishRequest]():
		enum("conclusion", "passed", "failed", "inconclusive")
		field("summary", schemaMap{"minLength": 1, "maxLength": 8192, "x-maxBytes": 8192, "pattern": "\\S", "description": "Evidence-based conclusion; requires a running lab, then releases resources."})
	case reflect.TypeFor[ExtendRequest]():
		rangeOf("seconds", 1, 86400)
		field("reason", schemaMap{"minLength": 1, "maxLength": 1024, "x-maxBytes": 1024, "pattern": "\\S", "description": "Actual continued work and its purpose; effective total limit comes from service_get."})
	case reflect.TypeFor[NixRequest]():
		rangeOf("timeout_seconds", 0, 86400)
		field("upload_id", schemaMap{"pattern": wire.IDPattern.String(), "description": "Ready cache upload ID populated by nix run github:hellodword/agents-misc#vm-test-submit."})
	case reflect.TypeFor[ExecutionRecoverRequest]():
		enum("scope", "resources", "evidence")
	case reflect.TypeFor[StartRequest]():
		enum("mode", "finite", "service", "interactive")
		field("mode", schemaMap{"default": "finite", "description": "finite waits for process-group exit and output; service/interactive waits for confirmed start."})
		enum("context", "service", "desktop")
		field("context", schemaMap{"default": "service", "description": "service: Linux root or Windows LocalSystem. desktop: Windows logged-in elevated administrator; rejected if unavailable. See node guest.command_environment."})
		rangeOf("timeout_seconds", 0, 30*86400)
		field("timeout_seconds", schemaMap{"default": 0, "description": "Independent process deadline; 0 leaves cancellation to task lifecycle (guest maximum 30 days)."})
	case reflect.TypeFor[ExecRequest]():
		rangeOf("timeout_seconds", 0, 30)
		field("timeout_seconds", schemaMap{"default": 10, "description": "0 or omission uses 10 seconds. Diagnostic Guest Control execution, without durable supervisor semantics."})
		field("argv", schemaMap{
			"prefixItems": []any{schemaMap{"type": "string", "maxLength": 32768, "x-maxBytes": 32768, "pattern": "^(?:/|[A-Za-z]:[\\\\/])[^\\x00]*$"}},
			"description": "Direct Guest Control argv; argv[0] must be an absolute guest executable path (no PATH lookup or shell expansion).",
		})
	case reflect.TypeFor[TemplateListRequest]():
		rangeOf("limit", 0, 200)
		field("limit", schemaMap{"default": 50})
		field("cursor", schemaMap{"description": "Last template name from next_cursor; omit for the first page."})
	case reflect.TypeFor[UploadObjectsRequest]():
		rangeOf("limit", 0, 200)
		field("cursor", schemaMap{"description": "Last object name from next_cursor; omit for the first page."})
	case reflect.TypeFor[CommandInputReadRequest]():
		field("sequence", schemaMap{"minimum": 0})
		rangeOf("byte_limit", 0, 65536)
		field("byte_limit", schemaMap{"default": 65536, "description": "0 or omission uses 65536 bytes; maximum 65536 bytes."})
	case reflect.TypeFor[CollectionRequest](), reflect.TypeFor[LabCollectionRequest]():
		field("cursor", schemaMap{"minimum": 0})
		rangeOf("limit", 0, 200)
	case reflect.TypeFor[ExecutionExtendRequest]():
		rangeOf("seconds", 1, 86400)
		field("reason", schemaMap{"minLength": 1, "maxLength": 1024, "x-maxBytes": 1024, "pattern": "\\S"})
	case reflect.TypeFor[InputRequest]():
		rangeOf("sequence", 0, wire.InputPacketCount-1)
		field("data", schemaMap{"maxLength": wire.InputPacketLimit, "x-maxBytes": wire.InputPacketLimit, "description": "Raw UTF-8 text, including NUL if required; not base64. Maximum 65536 UTF-8 bytes."})
		field("eof", schemaMap{"default": false, "description": "Close stdin after this packet; no later packet is accepted. Explicit EOF is required."})
	case reflect.TypeFor[TransferRequest]():
		enum("kind", "file", "cache")
		field("kind", schemaMap{"description": "file: single-file guest input declaring one \"blob\" object in PUT <url>/manifest; cache: Nix binary cache input prepared by vm-test-submit."})
	case reflect.TypeFor[PutRequest](), reflect.TypeFor[GetRequest]():
		field("path", schemaMap{"maxLength": 32768, "x-maxBytes": 32768, "pattern": "^(?:/|[A-Za-z]:[\\\\/])[^\\x00]*$", "description": "Absolute guest path. For put, create and verify the parent directory first; transfer must be fully uploaded. Get archives a file/directory without host extraction."})
	case reflect.TypeFor[PowerRequest]():
		enum("wait_until", "ready", "power_state")
		enum("action", "start", "shutdown", "reboot", "poweroff", "pause", "resume", "reset")
		field("action", schemaMap{"description": "Hypervisor/node power control. Desktop environments may prompt on ACPI shutdown; use poweroff or a guest command for non-interactive stop. pause/resume does not test guest OS sleep or hibernation."})
	case reflect.TypeFor[GUIRequest]():
		enum("max_guest_resolution", "any", "auto")
	case reflect.TypeFor[EndpointRequest]():
		enum("protocol", "tcp", "udp")
		rangeOf("port", 1, 65535)
	case reflect.TypeFor[DisplayRequest]():
		rangeOf("width", 320, 16384)
		rangeOf("height", 200, 16384)
		schema["dependentRequired"] = map[string][]string{"width": {"height"}, "height": {"width"}}
		schema["anyOf"] = []any{schemaMap{"required": []string{"width", "height"}}, schemaMap{"required": []string{"auto_resize"}}}
	case reflect.TypeFor[InputNodeRequest]():
		enum("action", "move", "click", "drag", "scroll", "release", "scancodes")
		field("button", schemaMap{"enum": []int{0, 1, 2, 4}, "default": 0, "description": "0/omission selects left for click/drag; 1 left, 2 right, 4 middle. Other actions ignore button."})
		rangeOf("dz", -100, 100)
		rangeOf("dw", -100, 100)
		for _, name := range []string{"x", "y", "end_x", "end_y"} {
			rangeOf(name, -2147483648, 2147483647)
		}
		field("scancodes", schemaMap{"minItems": 1, "maxItems": 256, "items": schemaMap{"type": "string", "pattern": scanCode.String()}, "description": "Two hex digits per scan byte; coordinate fields do not apply."})
		schema["if"] = schemaMap{"properties": schemaMap{"action": schemaMap{"const": "scancodes"}}}
		schema["then"] = schemaMap{"required": []string{"scancodes"}}
		schema["else"] = schemaMap{"not": schemaMap{"required": []string{"scancodes"}}}
	case reflect.TypeFor[MediaRequest]():
		enum("device", "camera", "audio_input", "audio_output")
		field("camera", schemaMap{"pattern": wire.NamePattern.String(), "description": "Allowed camera alias from template_list; required when device is camera."})
		schema["if"] = schemaMap{"properties": schemaMap{"device": schemaMap{"const": "camera"}}}
		schema["then"] = schemaMap{"required": []string{"camera"}}
		schema["else"] = schemaMap{"not": schemaMap{"required": []string{"camera"}}}
	case reflect.TypeFor[CaptureRequest]():
		enum("kind", "video", "nic", "metrics")
	case reflect.TypeFor[NetworkRequest]():
		field("internet", schemaMap{"description": "Allow public IPv4 TCP/UDP and upstream DNS. LAN, DHCP, local DNS and published endpoints remain available when false."})
	case reflect.TypeFor[LabRequest]():
		enum("egress", network.Host, network.HostReal)
		field("egress", schemaMap{"default": network.Host, "description": "Fixed for this lab. host uses VirtualBox NAT DNS and host policy including FakeIP. host-real uses the host real-address resolver on loopback port 5300 for applications requiring public IPs."})
		field("internet", schemaMap{"default": true, "description": "Allow public IPv4 TCP/UDP and upstream DNS from boot. Toggle later via network_set."})
		field("upload_ids", schemaMap{"maxItems": 256, "uniqueItems": true, "items": schemaMap{"type": "string", "pattern": wire.IDPattern.String()}})
		field("nodes", schemaMap{"maxItems": 64, "description": "0..64 independent nodes; [] creates a router-only lab. Effective resource limits are in service_get."})
		rangeOf("timeout_seconds", 0, 86400)
		field("lan", schemaMap{"description": "Private IPv4 CIDR; omitted uses the configured lab subnet."})
	case reflect.TypeFor[NodeMedia]():
		field("camera", schemaMap{"pattern": wire.NamePattern.String(), "description": "Allowed camera alias from template_list to attach at boot; omit to keep camera disabled."})
	case reflect.TypeFor[NodeRequest]():
		field("name", schemaMap{"pattern": wire.NamePattern.String()})
		field("template", schemaMap{"pattern": wire.NamePattern.String(), "description": "Template alias from template_list."})
		field("cpus", schemaMap{"minimum": 0, "description": "0/omission uses template default; maximum from template_list."})
		field("memory_mib", schemaMap{"minimum": 0, "description": "0/omission uses template default; effective value >=128 and <= template maximum."})
		field("gui", schemaMap{"description": "VirtualBox host window frontend (default false runs headless); guest desktop sessions, command_start(context=\"desktop\"), and node_screenshot work with gui: false."})
		field("media", schemaMap{"description": "Requested media capabilities (default disabled); set media.camera to an allowed alias from template_list to attach a camera."})
	}
}

type compiledArguments struct {
	full       *jsonschema.Resolved
	properties map[string]*jsonschema.Resolved
	schema     schemaMap
}

var argumentSchemas sync.Map

func compiledSchema(t reflect.Type) *compiledArguments {
	if v, ok := argumentSchemas.Load(t); ok {
		return v.(*compiledArguments)
	}
	value := Schema(t)
	compile := func(v any) *jsonschema.Resolved {
		var s jsonschema.Schema
		if err := json.Unmarshal(wire.JSON(v), &s); err != nil {
			panic(err)
		}
		r, err := s.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
		if err != nil {
			panic(err)
		}
		return r
	}
	c := &compiledArguments{full: compile(value), schema: value, properties: map[string]*jsonschema.Resolved{}}
	for name, p := range value["properties"].(schemaMap) {
		c.properties[name] = compile(p)
	}
	v, _ := argumentSchemas.LoadOrStore(t, c)
	return v.(*compiledArguments)
}

func validByteLengths(schema schemaMap, value any) bool {
	if s, ok := value.(string); ok {
		if max, ok := schema["x-maxBytes"].(int); ok && len(s) > max {
			return false
		}
	}
	if object, ok := value.(map[string]any); ok {
		properties, _ := schema["properties"].(schemaMap)
		additional, _ := schema["additionalProperties"].(schemaMap)
		for key, v := range object {
			p, _ := properties[key].(schemaMap)
			if p == nil {
				p = additional
			}
			if p != nil && !validByteLengths(p, v) {
				return false
			}
		}
	}
	if items, ok := value.([]any); ok {
		prefixes, _ := schema["prefixItems"].([]any)
		rest, _ := schema["items"].(schemaMap)
		for i, v := range items {
			item := rest
			if i < len(prefixes) {
				if p, ok := prefixes[i].(schemaMap); ok {
					item = p
				}
			}
			if item != nil && !validByteLengths(item, v) {
				return false
			}
		}
	}
	return true
}

func validateArguments(t reflect.Type, raw []byte) error {
	c := compiledSchema(t)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return wire.Fail("invalid_argument", "Expected tool arguments object")
	}
	if c.full.Validate(value) == nil && validByteLengths(c.schema, value) {
		return nil
	}
	// Library errors contain caller values. Return field names/constraints rather
	// than echoing command arguments, credentials or input in a diagnostic.
	fields := []string{}
	props := c.schema["properties"].(schemaMap)
	allowed := make([]string, 0, len(props))
	for name := range props {
		allowed = append(allowed, name)
	}
	sort.Strings(allowed)
	unknown := []string{}
	for name := range value {
		if _, ok := props[name]; !ok {
			if requestPattern.MatchString(name) {
				unknown = append(unknown, name)
			} else {
				unknown = append(unknown, "<invalid_field_name>")
			}
		}
	}
	sort.Strings(unknown)
	for name, validator := range c.properties {
		v, exists := value[name]
		if exists && (validator.Validate(v) != nil || !validByteLengths(props[name].(schemaMap), v)) {
			fields = append(fields, name)
		}
	}
	for _, name := range c.schema["required"].([]string) {
		if _, ok := value[name]; !ok {
			fields = append(fields, name)
		}
	}
	if len(unknown) > 0 {
		fields = append(fields, unknown...)
	}
	sort.Strings(fields)
	if len(fields) == 0 {
		fields = append(fields, "cross_field_constraints")
	}
	details := map[string]any{"fields": fields, "next_action": "Inspect tools/list for field constraints; correct parameters and use a new request_id for a changed mutation"}
	if len(unknown) > 0 {
		details["unknown_fields"] = unknown
		details["allowed_fields"] = allowed
	}
	return &wire.Error{Code: "invalid_argument", Message: "Arguments do not match the tool input schema", Details: details}
}
