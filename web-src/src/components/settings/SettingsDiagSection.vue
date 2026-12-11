<script setup lang="ts">
// 诊断分区(P2-2c):把 /context all 与 /cache 两段**纯文本诊断**搬到面板里。
//
// 为什么必须进界面:本批(P1/P2)的验收数字全从 /context all 读(工具段字节、折叠记账),
// 只有命令面板文本就没法并排比对"改前 / 改后";/cache 的前缀指纹同理是排查缓存失配的
// 唯一入口。两个命令都零模型请求、零写盘,所以放开点也无副作用。
//
// 状态在父层(与其它分区同一纪律,见 settings-ctx.test.ts):本组件只 inject。
// 刻意不做"美化解析":诊断的价值在**原文数字**,拆成卡片反而让人对不上命令行输出。
import { computed, inject } from 'vue'
import { SETTINGS_CTX, type SettingsCtx } from '../settings/ctx'

const { diagBusy, diagErr, diagOut, runDiag } = inject(SETTINGS_CTX) as SettingsCtx

const anyOut = computed(() => diagOut.value.context || diagOut.value.cache)
</script>

<template>
  <section data-sec="diag" class="sec">
    <h3 class="h">
      诊断
      <span class="h-sub">上下文占用 / 前缀缓存</span>
    </h3>
    <p class="dim">
      两条命令都是只读诊断（不发模型请求、不写盘）。改上下文相关代码前后各跑一次
      <code>/context all</code>，比工具段字节与折叠记账即可。
    </p>
    <div class="diag-actions">
      <button class="btn" :disabled="!!diagBusy" @click="runDiag('context')">
        {{ diagBusy === 'context' ? '读取中…' : '上下文占用（/context all）' }}
      </button>
      <button class="btn" :disabled="!!diagBusy" @click="runDiag('cache')">
        {{ diagBusy === 'cache' ? '读取中…' : '前缀缓存（/cache）' }}
      </button>
    </div>
    <p v-if="diagErr" class="danger-text">{{ diagErr }}</p>
    <div v-if="anyOut" class="diag-out">
      <template v-if="diagOut.context">
        <h4 class="h-sub">/context all</h4>
        <pre class="mono">{{ diagOut.context }}</pre>
      </template>
      <template v-if="diagOut.cache">
        <h4 class="h-sub">/cache</h4>
        <pre class="mono">{{ diagOut.cache }}</pre>
      </template>
    </div>
  </section>
</template>

<style scoped>
/* 与父面板同一份令牌(单强调色 + 语义色),只补这段自己的两处布局。 */
.diag-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  margin: 8px 0 10px;
}
.diag-out pre {
  max-height: 380px;
  overflow: auto;
  padding: 10px;
  border-radius: var(--radius-md);
  border: 1px solid var(--line);
  background: var(--surface);
  font-size: 12px;
  white-space: pre-wrap;
  word-break: break-word;
}
</style>