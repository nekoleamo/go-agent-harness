// MaxOutputTokens 单测（host-llm）：只读已有聚合缓存、绝不发网络请求。
//
// 这条契约是 internal/llmjson 的 OutputSpace 提的要求：后台摘要的失败重试路径要拿它夹取
// 升档预算，为「抬不抬」去打一次 /models 是把诊断做得比任务本身贵。
package hostllm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// cacheSvc 直接塞聚合缓存(不经 ListAllModels —— 那会打端点),只测读侧。
func cacheSvc(t *testing.T, ttl time.Duration, lists ...sdk.ProviderModelList) *Service {
	t.Helper()
	s := &Service{}
	s.provModelsCache = lists
	s.provModelsAt = time.Now().Add(-ttl)
	return s
}

func modelsOf(id string, maxOut int) []sdk.ModelInfo {
	return []sdk.ModelInfo{{ID: id, MaxOutputTokens: maxOut}}
}

func TestMaxOutputTokens(t *testing.T) {
	s := cacheSvc(t, 0,
		sdk.ProviderModelList{Name: "a", Models: modelsOf("deepseek-chat", 8192)},
		sdk.ProviderModelList{Name: "b", Models: append(modelsOf("claude-sonnet-4-5", 64000), sdk.ModelInfo{ID: "no-cap", MaxOutputTokens: 0})},
		// 与路由同判的细分前缀:`glm-4-*` 命中;`glm-4v-flash` 不命中(路由也不会把它当 glm-4)
		sdk.ProviderModelList{Name: "c", Models: modelsOf("glm-4", 4096)},
		// 端点 id 带 :free 后缀、会话模型名不带(反向前缀)
		sdk.ProviderModelList{Name: "d", Models: modelsOf("x-model:free", 2048)},
	)
	cases := []struct {
		in   string
		want int
	}{
		{"deepseek-chat", 8192},
		{"claude-sonnet-4-5", 64000},
		{"glm-4-001", 4096}, // ID + "-" 前缀(与路由同判)
		{"glm-4v-flash", 0}, // 裸前缀不命中 —— 不然会夹到不相干模型的更小上限
		{"x-model", 2048},   // 端点 id 带 :free
		{"no-cap", 0},       // 端点没报 = 未知
		{"unknown-model", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := s.MaxOutputTokens(c.in); got != c.want {
			t.Fatalf("MaxOutputTokens(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// 缓存过期(与 ListAllModels 同一 TTL 口径)时必须报未知 —— 不能拿一份陈账去夹预算。
func TestMaxOutputTokensExpiredCacheIsUnknown(t *testing.T) {
	s := cacheSvc(t, provModelsTTL+time.Minute,
		sdk.ProviderModelList{Models: modelsOf("deepseek-chat", 8192)})
	if got := s.MaxOutputTokens("deepseek-chat"); got != 0 {
		t.Fatalf("过期缓存应报未知,得 %d", got)
	}
	// 无缓存同理(裸 Service 从没列过模型)
	if got := (&Service{}).MaxOutputTokens("deepseek-chat"); got != 0 {
		t.Fatalf("无缓存应报未知,得 %d", got)
	}
}

// 关键契约:它从不为了拿这个数去拉端点。冷缓存时 provider 明明可拉(本文件其它用例的搭法),
// 仍报未知且 hits=0;若实现改成调 ListAllModels/s.ListModels,hits 就变非 0。
func TestMaxOutputTokensNeverHitsNetwork(t *testing.T) {
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt64(&hits, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
	}))
	t.Cleanup(srv.Close)

	s := multiSvc(t)
	if err := s.AddProvider("local", srv.URL, "sk-t", "deepseek-chat"); err != nil {
		t.Fatal(err)
	}
	if got := s.MaxOutputTokens("deepseek-chat"); got != 0 {
		t.Fatalf("冷缓存应报未知,得 %d", got)
	}
	if n := atomic.LoadInt64(&hits); n != 0 {
		t.Fatalf("冷缓存不应触发拉取,被访问 %d 次", n)
	}
	// 最直接的证据:聚合缓存仍为 nil —— 实现里碰一下 ListAllModels 就会被填上
	if s.provModelsCache != nil {
		t.Fatal("不应触发聚合拉取(缓存被写了)")
	}

	// 热缓存:取值不打端点
	s.provModelsCache = []sdk.ProviderModelList{{BaseURL: srv.URL, Models: modelsOf("deepseek-chat", 8192)}}
	s.provModelsAt = time.Now()
	if got := s.MaxOutputTokens("deepseek-chat"); got != 8192 {
		t.Fatalf("应从缓存取值,得 %d", got)
	}
	if n := atomic.LoadInt64(&hits); n != 0 {
		t.Fatalf("读缓存不该打端点,被访问 %d 次", n)
	}
}

// 接口断言口径:internal/llmjson 用 `ll.(interface{ MaxOutputTokens(string) int })` 发现能力,
// 签名漂了会静默失效(退化成「永远未知」= 本批修复白做),所以在这里钉住。
func TestServiceSatisfiesOutputSpace(t *testing.T) {
	var llm sdk.LLMService = &Service{}
	if _, ok := any(llm).(interface{ MaxOutputTokens(model string) int }); !ok {
		t.Fatal("host-llm.Service 不再满足 internal/llmjson 的 OutputSpace 断言(签名漂移)")
	}
	if got := llm.Model(); got != "" {
		t.Fatalf("裸 Service 无模型(占位断言,防 llm 未使用): %q", got)
	}
}
