"""Model routing and settings.json for the Harbor adapter.

Kept free of a Harbor import so the routing rules can be checked without
the framework installed.
"""

from __future__ import annotations

from typing import Any

OPENROUTER = "openrouter"
GEMINI = "gemini-apikey"
ANTHROPIC = "anthropic"
OPENAI_RESPONSES = "openai-responses"
VLLM = "vllm"

OPENROUTER_PREFIX = "openrouter/"
GEMINI_PREFIX = "gemini/"
ANTHROPIC_PREFIX = "anthropic/"
OPENAI_PREFIX = "openai/"
VLLM_PREFIX = "vllm/"

_KNOWN_MODEL_PREFIXES = (
    OPENROUTER_PREFIX,
    GEMINI_PREFIX,
    ANTHROPIC_PREFIX,
    OPENAI_PREFIX,
    VLLM_PREFIX,
)

MIN_MAX_FIX_ROUNDS = 0
MAX_MAX_FIX_ROUNDS = 3
MIN_MAX_CONCURRENT = 1
MAX_MAX_CONCURRENT = 16

HOME = "/logs/agent/sagittarius-home"
# ResolveSettingsPath is $SAGITTARIUS_HOME/.sagittarius/settings.json.
SETTINGS = HOME + "/.sagittarius/settings.json"
TRAJECTORY = "/logs/agent/sagittarius-trajectory.json"
LOG = "/logs/agent/sagittarius.txt"
BINARY = "/usr/local/bin/sagittarius"

REPO = "undeadindustries/sagittarius"


class RouteError(ValueError):
    """The Harbor -m string or subagent configuration is invalid."""


def resolve_route(model_name: str, base_url: str | None) -> tuple[str, str]:
    """Return (provider id, model id) for a Harbor model string.

    base_url wins: any model name is sent to a generated openai-chat provider.
    Otherwise the string must be openrouter/<vendor>/<model>, gemini/<model>,
    anthropic/<model>, or openai/<model>.
    """
    name = (model_name or "").strip()
    url = (base_url or "").strip()
    if url:
        model = name.removeprefix(VLLM_PREFIX)
        if not model:
            raise RouteError("base_url is set but the model name is empty")
        return VLLM, model
    if name.startswith(OPENROUTER_PREFIX):
        model = name[len(OPENROUTER_PREFIX) :]
        if "/" not in model:
            raise RouteError(
                "OpenRouter needs a vendor and a model: "
                "-m openrouter/<vendor>/<model>"
            )
        return OPENROUTER, model
    if name.startswith(GEMINI_PREFIX):
        model = name[len(GEMINI_PREFIX) :]
        if not model:
            raise RouteError("gemini model is empty: -m gemini/<model>")
        return GEMINI, model
    if name.startswith(ANTHROPIC_PREFIX):
        model = name[len(ANTHROPIC_PREFIX) :]
        if not model:
            raise RouteError("anthropic model is empty: -m anthropic/<model>")
        return ANTHROPIC, model
    if name.startswith(OPENAI_PREFIX):
        model = name[len(OPENAI_PREFIX) :]
        if not model:
            raise RouteError("openai model is empty: -m openai/<model>")
        return OPENAI_RESPONSES, model
    raise RouteError(
        "unsupported model. Use -m openrouter/<vendor>/<model>, "
        "-m gemini/<model>, -m anthropic/<model>, -m openai/<model>, "
        "or any model with --agent-kwarg base_url=<openai-compatible URL>."
    )


def resolve_subagent_pin(
    model_spec: str,
    default_provider: str,
    base_url: str | None,
) -> tuple[str, str]:
    """Resolve a subagent model pin into (provider id, model id).

    Prefixed specs (openrouter/..., gemini/..., anthropic/..., openai/...,
    vllm/...) route to their named provider; bare model ids inherit
    default_provider.
    """
    raw = (model_spec or "").strip()
    if not raw:
        raise RouteError("subagent model pin cannot be empty")
    if raw.startswith(VLLM_PREFIX):
        if not (base_url or "").strip():
            raise RouteError("vllm/ subagent pin requires --agent-kwarg base_url=<URL>")
        return resolve_route(raw, base_url)
    if any(raw.startswith(prefix) for prefix in _KNOWN_MODEL_PREFIXES):
        return resolve_route(raw, None)
    return default_provider, raw


def release_asset(version: str, uname_m: str) -> tuple[str, str]:
    """Return (download URL, archive file name) for a GitHub release.

    version may be v0.21.0 or 0.21.0. uname -m x86_64 maps to amd64;
    aarch64 and arm64 map to arm64.
    """
    raw = version.strip().removeprefix("v")
    if not raw:
        raise RouteError("version is empty")
    arch = {
        "x86_64": "amd64",
        "amd64": "amd64",
        "aarch64": "arm64",
        "arm64": "arm64",
    }.get(uname_m.strip())
    if arch is None:
        raise RouteError(f"unsupported container architecture {uname_m!r}")
    filename = f"sagittarius_{raw}_linux_{arch}.tar.gz"
    url = f"https://github.com/{REPO}/releases/download/v{raw}/{filename}"
    return url, filename


def _ensure_provider_config(
    providers: dict[str, Any],
    custom: dict[str, Any],
    provider_id: str,
    model: str,
    *,
    base_url: str | None = None,
    context_limit: int | None = None,
    vllm_api_key_env: bool = False,
) -> None:
    """Register provider definition and instance entry if not already present."""
    if provider_id not in providers:
        providers[provider_id] = {"model": model}
    if provider_id in custom:
        return
    if provider_id == OPENROUTER:
        custom[OPENROUTER] = {
            "displayName": "OpenRouter",
            "baseUrl": "https://openrouter.ai/api/v1/chat/completions",
            "apiKeyEnvVar": "OPENROUTER_API_KEY",
            "wireFormat": "openai-chat",
            "defaultModel": model,
        }
    elif provider_id == ANTHROPIC:
        custom[ANTHROPIC] = {
            "displayName": "Anthropic",
            "baseUrl": "https://api.anthropic.com/v1/messages",
            "apiKeyEnvVar": "ANTHROPIC_API_KEY",
            "wireFormat": "anthropic",
            "defaultModel": model,
        }
    elif provider_id == OPENAI_RESPONSES:
        custom[OPENAI_RESPONSES] = {
            "displayName": "OpenAI Responses",
            "baseUrl": "https://api.openai.com/v1/responses",
            "apiKeyEnvVar": "OPENAI_API_KEY",
            "wireFormat": "openai-responses",
            "defaultModel": model,
        }
    elif provider_id == VLLM:
        definition: dict[str, Any] = {
            "displayName": "vLLM",
            "baseUrl": (base_url or "").strip(),
            "defaultModel": model,
            "wireFormat": "openai-chat",
        }
        if vllm_api_key_env:
            definition["apiKeyEnvVar"] = "VLLM_API_KEY"
        if context_limit is not None:
            definition["defaultContextLimit"] = context_limit
        custom[VLLM] = definition


def extract_subagent_metadata(data: dict[str, Any]) -> dict[str, Any]:
    """Extract parent-vs-subagent rollup metadata from an ATIF trajectory dict."""
    metrics = data.get("final_metrics") or {}
    extra = metrics.get("extra") or {}
    meta: dict[str, Any] = {}
    outcome = extra.get("outcome")
    if outcome:
        meta["outcome"] = outcome
    for key in (
        "subagent_count",
        "parent_total_tokens",
        "subagent_total_tokens",
        "parent_cost_usd",
        "subagent_cost_usd",
    ):
        val = extra.get(key)
        if val is not None:
            meta[key] = val
    return meta


def build_settings(
    provider_id: str,
    model: str,
    *,
    base_url: str | None = None,
    context_limit: int | None = None,
    temperature: float | None = None,
    reasoning_effort: str | None = None,
    vllm_api_key_env: bool = False,
    research_subagents: bool | None = None,
    coding_subagents: bool | None = None,
    review_subagents: bool | None = None,
    max_fix_rounds: int | None = None,
    subagent_max_concurrent: int | None = None,
    subagent_max_attempts: int | None = None,
    subagent_max_tool_rounds: int | None = None,
    subagent_model: str | None = None,
    research_model: str | None = None,
    coding_model: str | None = None,
    reviewer_model: str | None = None,
    script_tool: bool | None = None,
) -> dict[str, Any]:
    """Fresh settings for one trial. Keys stay in the environment."""
    if max_fix_rounds is not None and not (
        MIN_MAX_FIX_ROUNDS <= max_fix_rounds <= MAX_MAX_FIX_ROUNDS
    ):
        raise RouteError(
            f"max_fix_rounds={max_fix_rounds} out of range "
            f"[{MIN_MAX_FIX_ROUNDS}, {MAX_MAX_FIX_ROUNDS}]"
        )
    if subagent_max_concurrent is not None and not (
        MIN_MAX_CONCURRENT <= subagent_max_concurrent <= MAX_MAX_CONCURRENT
    ):
        raise RouteError(
            f"subagent_max_concurrent={subagent_max_concurrent} out of range "
            f"[{MIN_MAX_CONCURRENT}, {MAX_MAX_CONCURRENT}]"
        )
    if subagent_max_attempts is not None and subagent_max_attempts < 0:
        raise RouteError(
            f"subagent_max_attempts={subagent_max_attempts} must be >= 0"
        )
    if subagent_max_tool_rounds is not None and subagent_max_tool_rounds < 0:
        raise RouteError(
            f"subagent_max_tool_rounds={subagent_max_tool_rounds} must be >= 0"
        )

    model_cfg: dict[str, Any] = {}
    if temperature is not None:
        model_cfg["temperature"] = temperature
    if reasoning_effort:
        model_cfg["reasoningEffort"] = reasoning_effort
    if context_limit is not None:
        model_cfg["contextLimit"] = context_limit

    instance: dict[str, Any] = {"model": model}
    if model_cfg:
        instance["models"] = {model: model_cfg}

    providers: dict[str, Any] = {"active": provider_id, provider_id: instance}
    custom: dict[str, Any] = {}
    _ensure_provider_config(
        providers,
        custom,
        provider_id,
        model,
        base_url=base_url,
        context_limit=context_limit,
        vllm_api_key_env=vllm_api_key_env,
    )

    sagittarius_cfg: dict[str, Any] = {
        "maxToolRounds": 0,
        "sessions": {"autoTitle": "off"},
        "update": {"autoCheck": False},
    }
    if script_tool is not None:
        sagittarius_cfg["scriptToolEnabled"] = bool(script_tool)

    subagents: dict[str, Any] = {}
    if subagent_max_concurrent is not None:
        subagents["maxConcurrent"] = subagent_max_concurrent
    if subagent_max_attempts is not None:
        subagents["maxAttempts"] = subagent_max_attempts
    if subagent_max_tool_rounds is not None:
        subagents["maxToolRounds"] = subagent_max_tool_rounds

    def apply_pin(target: dict[str, Any], raw_pin: str) -> None:
        pin_provider, pin_model = resolve_subagent_pin(raw_pin, provider_id, base_url)
        _ensure_provider_config(
            providers,
            custom,
            pin_provider,
            pin_model,
            base_url=base_url,
            context_limit=context_limit if pin_provider == provider_id else None,
            vllm_api_key_env=vllm_api_key_env if pin_provider == VLLM else False,
        )
        target["provider"] = pin_provider
        target["model"] = pin_model

    if subagent_model:
        default_slot: dict[str, Any] = {}
        apply_pin(default_slot, subagent_model)
        subagents["default"] = default_slot

    research_cfg: dict[str, Any] = {}
    if research_subagents is not None:
        research_cfg["enabled"] = bool(research_subagents)
    if research_model:
        apply_pin(research_cfg, research_model)
    if research_cfg:
        subagents["research"] = research_cfg

    coding_cfg: dict[str, Any] = {}
    if coding_subagents is not None:
        coding_cfg["enabled"] = bool(coding_subagents)
    if coding_model:
        apply_pin(coding_cfg, coding_model)
    if coding_cfg:
        subagents["coding"] = coding_cfg

    reviewer_cfg: dict[str, Any] = {}
    if review_subagents is not None:
        reviewer_cfg["enabled"] = bool(review_subagents)
    if max_fix_rounds is not None:
        reviewer_cfg["maxFixRounds"] = max_fix_rounds
    if reviewer_model:
        apply_pin(reviewer_cfg, reviewer_model)
    if reviewer_cfg:
        subagents["reviewer"] = reviewer_cfg

    if subagents:
        sagittarius_cfg["subagents"] = subagents
    if custom:
        providers["custom"] = custom

    return {
        "sagittarius": sagittarius_cfg,
        "providers": providers,
    }
