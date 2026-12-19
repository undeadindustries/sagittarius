import unittest

from integrations.harbor.route import (
    ANTHROPIC,
    GEMINI,
    OPENAI_RESPONSES,
    OPENROUTER,
    SETTINGS,
    VLLM,
    RouteError,
    build_settings,
    extract_subagent_metadata,
    release_asset,
    resolve_route,
)


class ResolveRouteTest(unittest.TestCase):
    def test_openrouter_keeps_vendor(self):
        provider, model = resolve_route("openrouter/deepseek/deepseek-v4-flash", None)
        self.assertEqual(provider, OPENROUTER)
        self.assertEqual(model, "deepseek/deepseek-v4-flash")

    def test_gemini(self):
        provider, model = resolve_route("gemini/gemini-2.5-flash", None)
        self.assertEqual(provider, GEMINI)
        self.assertEqual(model, "gemini-2.5-flash")

    def test_anthropic(self):
        provider, model = resolve_route("anthropic/claude-sonnet-4-6", None)
        self.assertEqual(provider, ANTHROPIC)
        self.assertEqual(model, "claude-sonnet-4-6")

    def test_openai(self):
        provider, model = resolve_route("openai/gpt-5-codex", None)
        self.assertEqual(provider, OPENAI_RESPONSES)
        self.assertEqual(model, "gpt-5-codex")

    def test_base_url_overrides_prefix(self):
        provider, model = resolve_route(
            "Qwen/Qwen3-8B", "http://host.docker.internal:8000/v1"
        )
        self.assertEqual(provider, VLLM)
        self.assertEqual(model, "Qwen/Qwen3-8B")

    def test_vllm_prefix_stripped_when_base_url_set(self):
        _, model = resolve_route("vllm/Qwen/Qwen3-8B", "http://127.0.0.1:8000/v1")
        self.assertEqual(model, "Qwen/Qwen3-8B")

    def test_unknown_model_is_an_error(self):
        with self.assertRaises(RouteError):
            resolve_route("deepseek-chat", None)

    def test_openrouter_without_vendor_is_an_error(self):
        with self.assertRaises(RouteError):
            resolve_route("openrouter/deepseek-chat", None)

    def test_empty_anthropic_or_openai_is_an_error(self):
        with self.assertRaises(RouteError):
            resolve_route("anthropic/", None)
        with self.assertRaises(RouteError):
            resolve_route("openai/", None)


class SettingsTest(unittest.TestCase):
    def test_benchmark_defaults_and_optional_key(self):
        settings = build_settings(
            VLLM,
            "qwen",
            base_url="http://host:8000/v1",
            temperature=0,
            context_limit=32768,
        )
        self.assertEqual(settings["sagittarius"]["maxToolRounds"], 0)
        self.assertEqual(settings["sagittarius"]["sessions"]["autoTitle"], "off")
        self.assertFalse(settings["sagittarius"]["update"]["autoCheck"])
        self.assertNotIn("subagents", settings["sagittarius"])
        definition = settings["providers"]["custom"]["vllm"]
        self.assertNotIn("apiKeyEnvVar", definition)
        self.assertEqual(definition["baseUrl"], "http://host:8000/v1")
        self.assertEqual(
            settings["providers"]["vllm"]["models"]["qwen"]["temperature"], 0
        )

    def test_direct_anthropic_and_openai_provider_blocks(self):
        anth = build_settings(ANTHROPIC, "claude-sonnet-4-6")
        self.assertEqual(anth["providers"]["active"], ANTHROPIC)
        self.assertEqual(anth["providers"]["custom"][ANTHROPIC]["wireFormat"], "anthropic")
        self.assertEqual(anth["providers"]["custom"][ANTHROPIC]["apiKeyEnvVar"], "ANTHROPIC_API_KEY")

        oai = build_settings(OPENAI_RESPONSES, "gpt-5-codex")
        self.assertEqual(oai["providers"]["active"], OPENAI_RESPONSES)
        self.assertEqual(oai["providers"]["custom"][OPENAI_RESPONSES]["wireFormat"], "openai-responses")
        self.assertEqual(oai["providers"]["custom"][OPENAI_RESPONSES]["apiKeyEnvVar"], "OPENAI_API_KEY")

    def test_subagent_arm_b_and_cross_provider_pins(self):
        # Arm B: coding ON, reviewer explicitly OFF, research ON on OpenRouter while parent is Anthropic.
        settings = build_settings(
            ANTHROPIC,
            "claude-opus-5-5",
            research_subagents=True,
            coding_subagents=True,
            review_subagents=False,
            max_fix_rounds=0,
            subagent_max_concurrent=4,
            subagent_max_attempts=3,
            subagent_max_tool_rounds=25,
            research_model="openrouter/qwen/qwen3-coder",
            coding_model="claude-sonnet-4-6",
            script_tool=False,
        )
        sag = settings["sagittarius"]
        self.assertIs(sag["scriptToolEnabled"], False)
        sub = sag["subagents"]
        self.assertEqual(sub["maxConcurrent"], 4)
        self.assertEqual(sub["maxAttempts"], 3)
        self.assertEqual(sub["maxToolRounds"], 25)
        self.assertEqual(
            sub["research"],
            {"enabled": True, "provider": OPENROUTER, "model": "qwen/qwen3-coder"},
        )
        self.assertEqual(
            sub["coding"],
            {"enabled": True, "provider": ANTHROPIC, "model": "claude-sonnet-4-6"},
        )
        self.assertEqual(sub["reviewer"], {"enabled": False, "maxFixRounds": 0})
        # Secondary OpenRouter provider block must be provisioned automatically.
        self.assertIn(OPENROUTER, settings["providers"]["custom"])
        self.assertIn(OPENROUTER, settings["providers"])

    def test_subagent_range_validation(self):
        with self.assertRaises(RouteError):
            build_settings(GEMINI, "gemini-2.5-flash", max_fix_rounds=4)
        with self.assertRaises(RouteError):
            build_settings(GEMINI, "gemini-2.5-flash", subagent_max_concurrent=0)
        with self.assertRaises(RouteError):
            build_settings(GEMINI, "gemini-2.5-flash", subagent_max_attempts=-1)
        with self.assertRaises(RouteError):
            build_settings(GEMINI, "gemini-2.5-flash", subagent_max_tool_rounds=-1)

    def test_extract_subagent_metadata(self):
        meta = extract_subagent_metadata(
            {
                "final_metrics": {
                    "total_prompt_tokens": 2200,
                    "extra": {
                        "outcome": "completed",
                        "subagent_count": 3,
                        "parent_total_tokens": 1200,
                        "subagent_total_tokens": 1450,
                        "parent_cost_usd": 0.01,
                        "subagent_cost_usd": 0.012,
                    },
                }
            }
        )
        self.assertEqual(meta["outcome"], "completed")
        self.assertEqual(meta["subagent_count"], 3)
        self.assertEqual(meta["parent_total_tokens"], 1200)
        self.assertEqual(meta["subagent_total_tokens"], 1450)
        self.assertAlmostEqual(meta["parent_cost_usd"], 0.01)
        self.assertAlmostEqual(meta["subagent_cost_usd"], 0.012)

    def test_settings_path_matches_the_home_layout(self):
        self.assertTrue(SETTINGS.endswith("/.sagittarius/settings.json"))

    def test_release_asset_strips_v_and_maps_arch(self):
        url, name = release_asset("v0.21.0", "x86_64")
        self.assertEqual(name, "sagittarius_0.21.0_linux_amd64.tar.gz")
        self.assertTrue(url.endswith("/v0.21.0/" + name))


if __name__ == "__main__":
    unittest.main()
