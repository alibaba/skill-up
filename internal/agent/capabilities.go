package agent

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/credential"
	"github.com/alibaba/skill-up/internal/logging"
)

// Protocol identifies the wire protocol selected by an agent adapter.
type Protocol = credential.Protocol

const (
	// ProtocolAnthropic is the Anthropic-compatible messages protocol.
	ProtocolAnthropic = credential.ProtocolAnthropic
	// ProtocolOpenAI is the OpenAI-compatible protocol used by Codex and Qwen Code.
	ProtocolOpenAI = credential.ProtocolOpenAI
	// ProtocolGemini is Antigravity's native Gemini API protocol.
	ProtocolGemini Protocol = "gemini"
	// ProtocolQoder is Qoder CLI's managed local protocol and authentication flow.
	ProtocolQoder = credential.ProtocolQoder
	// ProtocolKiro uses Kiro CLI's native connection.
	ProtocolKiro = credential.ProtocolKiro
	// ProtocolCustom delegates protocol behavior to a custom engine definition.
	ProtocolCustom = credential.ProtocolCustom
)

// ModelPolicy describes how an adapter handles an explicitly requested model.
type ModelPolicy string

const (
	// ModelPolicyPassthrough forwards any non-empty model to the adapter.
	ModelPolicyPassthrough ModelPolicy = "passthrough"
	// ModelPolicyCodexProvider requires a usable Codex provider configuration.
	ModelPolicyCodexProvider ModelPolicy = "codex_provider"
)

// Capabilities declares the configuration surface consumed by an adapter.
// Version support describes adapter selection and enforcement; static version
// observation is handled by the runtime preflight.
type Capabilities struct {
	Protocol        Protocol
	ModelPolicy     ModelPolicy
	SupportsBaseURL bool
	SupportsVersion bool
	SupportedKwargs []string
	ArbitraryKwargs bool
}

var (
	claudeCodeKwargs = []string{KwargAuthMode}
	codexKwargs      = []string{
		KwargWireAPI,
		KwargBypassSandbox,
		KwargMaxJSONLRecordBytes,
		KwargMaxJSONLOutputBytes,
	}
	qoderKwargs = []string{KwargEdition}
)

// CapabilitiesForEngine returns the explicit configuration contract for an adapter.
func CapabilitiesForEngine(engineName string) Capabilities {
	switch engineName {
	case agentkind.ClaudeCode, agentkind.ClaudeCodeAlias:
		return Capabilities{
			Protocol:        ProtocolAnthropic,
			ModelPolicy:     ModelPolicyPassthrough,
			SupportsBaseURL: true,
			SupportsVersion: agentkind.SupportsVersion(engineName),
			SupportedKwargs: slices.Clone(claudeCodeKwargs),
		}
	case agentkind.Codex:
		return Capabilities{
			Protocol:        ProtocolOpenAI,
			ModelPolicy:     ModelPolicyCodexProvider,
			SupportsBaseURL: true,
			SupportsVersion: agentkind.SupportsVersion(engineName),
			SupportedKwargs: slices.Clone(codexKwargs),
		}
	case agentkind.Copilot, agentkind.CopilotCLIAlias:
		return Capabilities{Protocol: ProtocolOpenAI, ModelPolicy: ModelPolicyPassthrough, SupportsBaseURL: true, SupportsVersion: agentkind.SupportsVersion(engineName)}
	case agentkind.Antigravity, agentkind.AntigravityCLIAlias, agentkind.AgyAlias:
		return Capabilities{Protocol: ProtocolOpenAI, ModelPolicy: ModelPolicyPassthrough, SupportsBaseURL: true, SupportsVersion: agentkind.SupportsVersion(engineName)}
	case agentkind.Kiro, agentkind.KiroCLIAlias:
		return Capabilities{Protocol: ProtocolKiro, ModelPolicy: ModelPolicyPassthrough, SupportedKwargs: []string{KwargTrustTools}}
	case agentkind.OpenCode:
		return Capabilities{Protocol: ProtocolOpenAI, ModelPolicy: ModelPolicyPassthrough, SupportsBaseURL: true, SupportsVersion: agentkind.SupportsVersion(engineName)}
	case agentkind.QoderCLI, agentkind.QoderAlias, agentkind.QoderCLIAlias:
		return Capabilities{
			Protocol:        ProtocolQoder,
			ModelPolicy:     ModelPolicyPassthrough,
			SupportedKwargs: slices.Clone(qoderKwargs),
		}
	case agentkind.QwenCode, agentkind.QwenCodeAlias, agentkind.QwenAlias:
		return Capabilities{Protocol: ProtocolOpenAI, ModelPolicy: ModelPolicyPassthrough, SupportsBaseURL: true, SupportsVersion: agentkind.SupportsVersion(engineName)}
	default:
		return Capabilities{
			Protocol:    ProtocolCustom,
			ModelPolicy: ModelPolicyPassthrough,
		}
	}
}

// ResolveAdapterConfig applies an adapter's capability contract to an already
// merged role configuration. Requested values remain intact while applied
// fields record the version and model that skill-up will forward to the CLI.
// It does not claim that the CLI ultimately selected them: local CLI
// configuration may override the model, and runtime identity is observed
// separately.
func ResolveAdapterConfig(params credential.ResolvedAgentConfig, resolver *credential.Resolver) credential.ResolvedAgentConfig {
	if params.Role == "" {
		params.Role = credential.AgentRoleRunner
	}
	params.Kwargs = maps.Clone(params.Kwargs)
	params.Warnings = slices.Clone(params.Warnings)

	capabilities := CapabilitiesForEngine(params.Engine)
	if params.Engine == agentkind.OpenCode && params.Provider == agentProviderAnthropic {
		capabilities.Protocol = ProtocolAnthropic
	}
	if agentkind.IsAntigravity(params.Engine) && strings.EqualFold(strings.TrimSpace(params.Provider), "gemini") {
		capabilities.Protocol = ProtocolGemini
	}
	params.Protocol = string(capabilities.Protocol)
	connection := resolveModelConnection(params, resolver, capabilities.Protocol)
	params.AppliedAPIKey = connection.APIKey
	params.AppliedBaseURL = connection.BaseURL
	params.AppliedProvider = resolveAppliedProvider(&params, capabilities)
	params.AppliedModel = resolveAppliedModel(&params, capabilities)
	// Materialization is engine-specific: the adapter that knows how its CLI
	// receives a model id reconstructs it here, before the command, telemetry
	// and the run report consume the same applied value (#383, #399).
	switch params.Engine {
	case agentkind.QwenCode, agentkind.QwenCodeAlias, agentkind.QwenAlias:
		params.AppliedModel = materializeQwenModel(params)
	}
	validateBaseURL(&params, capabilities)
	resolveAppliedVersion(&params, capabilities)
	validateKwargs(&params, capabilities)
	validateWireAuthMode(&params, &connection)
	params.AppliedConnection = appliedModelConnection(params, connection)
	return params
}

// ValidateJudgeAdapterConfig rejects known protocol mismatches and model
// overrides that an adapter would silently discard. Provider namespaces with
// an explicit endpoint for the selected protocol remain supported.
func ValidateJudgeAdapterConfig(params credential.ResolvedAgentConfig, resolver *credential.Resolver) error {
	wantedProtocol := Protocol("")
	switch params.Provider {
	case agentProviderAnthropic:
		wantedProtocol = ProtocolAnthropic
	case agentProviderOpenAI:
		wantedProtocol = ProtocolOpenAI
	}
	protocol := Protocol(params.Protocol)
	if wantedProtocol != "" && wantedProtocol != protocol && (protocol == ProtocolOpenAI || protocol == ProtocolAnthropic) {
		provider, _ := resolver.GetProviderConfiguration(params.Provider)
		if _, explicit := provider.Endpoints[protocol]; !explicit {
			return fmt.Errorf("judge engine %q uses %s protocol, incompatible with provider %q; configure judge.engine explicitly or a provider endpoint for %s", params.Engine, protocol, params.Provider, protocol)
		}
	}
	if params.Model != "" && params.AppliedModel == "" {
		return fmt.Errorf("judge engine %q cannot apply model %q for provider %q; configure a compatible judge.engine and model connection", params.Engine, params.Model, params.Provider)
	}
	return nil
}

func resolveModelConnection(
	params credential.ResolvedAgentConfig,
	resolver *credential.Resolver,
	protocol credential.Protocol,
) credential.ResolvedModelConnection {
	if params.AppliedConnection.Protocol == protocol {
		return params.AppliedConnection
	}
	if resolver == nil {
		resolved := credential.ResolvedModelConnection{
			Provider:      params.Provider,
			Protocol:      protocol,
			APIKey:        params.APIKey,
			BaseURL:       params.BaseURL,
			APIKeySet:     params.APIKeySource != "" || params.APIKey != "",
			BaseURLSet:    params.BaseURLSource != "" || params.BaseURL != "",
			APIKeySource:  params.APIKeySource,
			BaseURLSource: params.BaseURLSource,
			AuthMode:      credential.AuthModeAgentLocal,
			RoutingMode:   credential.RoutingModeAgentLocal,
		}
		if resolved.APIKey != "" {
			resolved.AuthMode = credential.AuthModeInjected
		}
		if resolved.BaseURL != "" {
			resolved.RoutingMode = credential.RoutingModeExplicit
		}
		return resolved
	}

	spec := credential.ModelConnectionSpec{
		Provider: params.Provider,
		Protocol: protocol,
	}
	if value, ok := explicitConnectionValue(params.APIKey, params.APIKeySource); ok {
		spec.APIKey = value
	}
	if value, ok := explicitConnectionValue(params.BaseURL, params.BaseURLSource); ok {
		spec.BaseURL = value
	}
	return resolver.ResolveModelConnection(spec)
}

func explicitConnectionValue(value string, source credential.ValueSource) (credential.ConnectionValue, bool) {
	if source == "" && value == "" {
		return credential.ConnectionValue{}, false
	}
	if source == credential.ValueSourceEnv || source == credential.ValueSourceResolver {
		return credential.ConnectionValue{}, false
	}
	return credential.ExplicitConnectionValue(value, source), true
}

func appliedModelConnection(
	params credential.ResolvedAgentConfig,
	resolved credential.ResolvedModelConnection,
) credential.ResolvedModelConnection {
	apiKeyChanged := resolved.APIKey != params.AppliedAPIKey
	baseURLChanged := resolved.BaseURL != params.AppliedBaseURL
	resolved.Provider = params.AppliedProvider
	resolved.APIKey = params.AppliedAPIKey
	resolved.BaseURL = params.AppliedBaseURL
	if apiKeyChanged {
		resolved.APIKeySet = params.AppliedAPIKey != ""
		if !resolved.APIKeySet {
			resolved.APIKeySource = ""
		}
	}
	if baseURLChanged {
		resolved.BaseURLSet = params.AppliedBaseURL != ""
		if !resolved.BaseURLSet {
			resolved.BaseURLSource = ""
		}
	}
	resolved.AuthMode = credential.AuthModeAgentLocal
	if resolved.APIKey != "" {
		resolved.AuthMode = credential.AuthModeInjected
	}
	resolved.RoutingMode = credential.RoutingModeAgentLocal
	if resolved.BaseURL != "" {
		resolved.RoutingMode = credential.RoutingModeExplicit
	}
	return resolved
}

func resolveAppliedProvider(params *credential.ResolvedAgentConfig, capabilities Capabilities) string {
	if capabilities.Protocol == ProtocolKiro && (params.Provider != "" || params.APIKey != "" || params.BaseURL != "") {
		params.Warnings = appendUniqueWarning(params.Warnings, "Kiro ignores provider, API key and base URL overrides. Sign in to Kiro or set KIRO_API_KEY in the runtime.")
	}
	if capabilities.Protocol == ProtocolQoder || capabilities.Protocol == ProtocolKiro {
		// These CLIs own routing and authentication.
		params.AppliedAPIKey = ""
		params.AppliedBaseURL = ""
		return ""
	}
	if capabilities.ModelPolicy == ModelPolicyCodexProvider {
		if reason := codexCustomProviderUnavailableReason(params.Provider, params.AppliedBaseURL); reason != "" {
			params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
				"engine %q cannot apply provider %q: provider %s; the provider override, endpoint, and provider-scoped credential are omitted and local Codex settings will be used",
				params.Engine, params.Provider, reason,
			))
			params.AppliedAPIKey = ""
			params.AppliedBaseURL = ""
			return ""
		}
		if params.AppliedBaseURL == "" {
			// Codex receives no model_provider override in this case. Even an
			// explicit provider namespace cannot prove which local provider Codex
			// ultimately selects.
			return ""
		}
		if params.Provider == "" || params.Provider == agentProviderOpenAI {
			return codexOpenAIOverrideProvider
		}
	}
	return params.Provider
}

func resolveAppliedModel(params *credential.ResolvedAgentConfig, capabilities Capabilities) string {
	requested := strings.TrimSpace(params.Model)
	if requested == "" {
		return ""
	}
	if capabilities.ModelPolicy == ModelPolicyCodexProvider {
		if reason := codexCustomProviderUnavailableReason(params.Provider, params.AppliedBaseURL); reason != "" {
			return ""
		}
	}

	return requested
}

func validateBaseURL(params *credential.ResolvedAgentConfig, capabilities Capabilities) {
	if params.AppliedBaseURL == "" || capabilities.SupportsBaseURL {
		return
	}
	params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
		"engine %q does not support base_url; the configured endpoint is ignored",
		params.Engine,
	))
	params.AppliedBaseURL = ""
}

func resolveAppliedVersion(params *credential.ResolvedAgentConfig, capabilities Capabilities) {
	params.AppliedVersion = ""
	if params.Version != "" {
		switch {
		case !capabilities.SupportsVersion:
			params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
				"engine %q does not support engine.version; the configured version %q is ignored",
				params.Engine, params.Version,
			))
		case !agentkind.IsExactVersion(params.Version):
			params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
				"engine %q requires an exact semantic version for version selection; the configured version %q is ignored",
				params.Engine, params.Version,
			))
		default:
			params.AppliedVersion = params.Version
		}
	}
}

func validateKwargs(params *credential.ResolvedAgentConfig, capabilities Capabilities) {
	if len(params.Kwargs) == 0 || capabilities.ArbitraryKwargs {
		return
	}

	supported := make(map[string]struct{}, len(capabilities.SupportedKwargs))
	for _, key := range capabilities.SupportedKwargs {
		supported[key] = struct{}{}
	}
	keys := make([]string, 0, len(params.Kwargs))
	for key := range params.Kwargs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := params.Kwargs[key]
		if _, ok := supported[key]; !ok {
			params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
				"engine %q does not support kwarg %q; the configured value is ignored",
				params.Engine, key,
			))
			delete(params.Kwargs, key)
			continue
		}
		validateKwargValue(params, key, value)
	}
}

func validateKwargValue(params *credential.ResolvedAgentConfig, key, value string) {
	switch key {
	case KwargEdition:
		edition := strings.ToLower(strings.TrimSpace(value))
		if edition == "" || edition == qoderEditionGlobal || edition == qoderEditionCN {
			return
		}
		params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
			"engine %q does not support the configured edition; edition %q will be used",
			params.Engine, qoderEditionGlobal,
		))
		params.Kwargs[key] = qoderEditionGlobal
	case KwargBypassSandbox:
		if _, err := strconv.ParseBool(strings.TrimSpace(value)); err == nil {
			return
		}
		params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
			"engine %q requires boolean kwarg %q; the configured value is ignored",
			params.Engine, key,
		))
		delete(params.Kwargs, key)
	case KwargMaxJSONLRecordBytes, KwargMaxJSONLOutputBytes:
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err == nil && parsed > 0 {
			return
		}
		params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
			"engine %q requires positive integer kwarg %q; the configured value is ignored",
			params.Engine, key,
		))
		delete(params.Kwargs, key)
	case KwargAuthMode:
		mode := strings.ToLower(strings.TrimSpace(value))
		if mode == "" || mode == credential.WireAuthModeAPIKey || mode == credential.WireAuthModeBearer {
			if mode != "" {
				params.Kwargs[key] = mode
			}
			return
		}
		params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
			"engine %q requires kwarg %q to be %q or %q; the configured value is ignored",
			params.Engine, key, credential.WireAuthModeAPIKey, credential.WireAuthModeBearer,
		))
		delete(params.Kwargs, key)
	}
}

func validateWireAuthMode(params *credential.ResolvedAgentConfig, connection *credential.ResolvedModelConnection) {
	mode := strings.ToLower(strings.TrimSpace(connection.WireAuthMode))
	if mode == "" || mode == credential.WireAuthModeAPIKey || mode == credential.WireAuthModeBearer {
		connection.WireAuthMode = mode
		return
	}
	params.Warnings = appendUniqueWarning(params.Warnings, fmt.Sprintf(
		"provider %q requires auth_mode to be %q or %q; the configured value is ignored",
		connection.Provider, credential.WireAuthModeAPIKey, credential.WireAuthModeBearer,
	))
	connection.WireAuthMode = ""
}

func appendUniqueWarning(warnings []string, warning string) []string {
	if slices.Contains(warnings, warning) {
		return warnings
	}
	return append(warnings, warning)
}

// LogAdapterConfig reports requested/applied values and actionable warnings.
func LogAdapterConfig(ctx context.Context, params credential.ResolvedAgentConfig) {
	logging.DebugContextf(
		ctx,
		"AGENT_CONFIG kind=%s engine=%s protocol=%s requested.provider=%s applied.provider=%s requested.model=%s applied.model=%s requested.version=%s applied.version=%s",
		params.Role, params.Engine, params.Protocol, params.Provider, params.AppliedProvider, params.Model, params.AppliedModel, params.Version, params.AppliedVersion,
	)
	for _, warning := range params.Warnings {
		logging.WarnContextf(ctx, "AGENT_CONFIG kind=%s engine=%s warning=%s", params.Role, params.Engine, warning)
	}
}
