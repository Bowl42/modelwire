package crosstest

import (
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	resolver "github.com/Bowl42/modelwire/upstream"
)

// TestDocumentedURLs pins, for endpoints whose base is not the API's root and for the model listings,
// the full URLs a codec's sample requests reach under the base the upstream package resolves for the catalog
// target, as the publisher's pages write them. TestEndpointURLs only proves no segment repeats; a base
// one level short (a bare host where the paths are relative to a deeper base) passes it and still sends
// every request to the wrong place.
func TestDocumentedURLs(t *testing.T) {
	cases := []struct {
		provider, site, endpoint, region, dialect string
		want                                      []string
	}{
		// https://www.volcengine.com/docs/6561/2608618 and 2608619 (standard edition),
		// https://www.volcengine.com/docs/6561/2608628 (flash edition).
		{"bytedance", "volcspeech", "asr", "", "volcspeech.asr_file", []string{
			"https://openspeech.bytedance.com/api/v3/auc/bigmodel/query",
			"https://openspeech.bytedance.com/api/v3/auc/bigmodel/submit",
		}},
		{"bytedance", "volcspeech", "asr", "", "volcspeech.asr_flash", []string{
			"https://openspeech.bytedance.com/api/v3/auc/bigmodel/recognize/flash",
		}},
		// The idle edition (volc.bigasr.auc_idle): .../idle/submit and .../idle/query (2608618, 2608619).
		{"bytedance", "volcspeech", "asr_idle", "", "volcspeech.asr_file", []string{
			"https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle/query",
			"https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle/submit",
		}},
		// https://www.volcengine.com/docs/6561/1598757 (unidirectional), 2670603 and 2670604 (async).
		{"bytedance", "volcspeech", "tts", "", "volcspeech.tts_async", []string{
			"https://openspeech.bytedance.com/api/v3/tts/query",
			"https://openspeech.bytedance.com/api/v3/tts/submit",
		}},
		// https://api-docs.deepseek.com/api/list-models: GET /models.
		{"deepseek", "api", "", "", "openai.models", []string{"https://api.deepseek.com/models"}},
		// https://platform.kimi.ai/docs/api/list-models and https://platform.kimi.com/docs/api/list-models.
		{"moonshot", "intl", "", "", "openai.models", []string{"https://api.moonshot.ai/v1/models"}},
		{"moonshot", "cn", "", "", "openai.models", []string{"https://api.moonshot.cn/v1/models"}},
		// https://aistudio.google.com/docs/openai, List models.
		{"google", "api", "openai_compat", "", "openai.models", []string{
			"https://generativelanguage.googleapis.com/v1beta/openai/models"}},
		// https://docs.aws.amazon.com/bedrock/latest/userguide/models-get-info.html: always /v1/models.
		{"amazon", "bedrock", "mantle", "us-east-1", "openai.models", []string{
			"https://bedrock-mantle.us-east-1.api.aws/v1/models"}},
	}
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		u, err := resolver.Resolve(cat, resolver.CatalogTarget{Provider: tc.provider, Site: tc.site,
			Endpoint: tc.endpoint, Region: tc.region, Dialects: []string{tc.dialect}})
		if err != nil {
			t.Errorf("%s/%s/%s: %v", tc.provider, tc.site, tc.endpoint, err)
			continue
		}
		base := u.Dialects[0].BaseURL
		var got []string
		for _, p := range samplePaths(tc.dialect) {
			got = append(got, dialect.JoinURL(base, p))
		}
		slices.Sort(got)
		got = slices.Compact(got)
		if !slices.Equal(got, tc.want) {
			t.Logf("sample error: %v", lastErr[tc.dialect])
			t.Errorf("%s under %s/%s: %v, want %v", tc.dialect, tc.site, tc.endpoint, got, tc.want)
		}
	}
}
