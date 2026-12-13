<script setup lang="ts">
// 会话检索库面板:浏览 / 清理 / 导入(与 `/memory prune|history|import` 同一实现)。
//
// 为什么单独一块而不是混进上面的记忆列表:两者是**不同的东西** ——
// 上面是结论层(user.md / projects/*.md,可写可删、会进上下文),
// 这里是会话检索库(mnemo.db:会话事件 + 从旧库导入的历史语料,只读、不进上下文)。
// 混在一起列,用户删一条"记忆"时会不知道删掉的是哪一类。
//
// 数据懒加载:点开这一段才拉(库可能有几十 MiB,不该在面板打开时就全拉一遍)。
import { ref } from "vue";
import { api } from "../../api";
import type { MemoryLibraryView } from "../../types";

const lib = ref<MemoryLibraryView | null>(null);
const busy = ref(false);
const msg = ref("");
const err = ref("");
const days = ref(180);
const importPath = ref("");
// exportPath 导出落点;**留空 = 用后端默认落点**(数据根 exports/ 下的时间戳文件名)。
// 以前把默认落点**预填进输入框**并在导出成功后回填返回路径 —— 时间戳名被冻住,
// 第二次点「导出」必撞「目标已存在」(409),要改路径或勾覆盖才能完成常见操作
// (2026-12-13 审查)。现在只当 placeholder 展示。
const exportPath = ref("");
// overwrite 目标已存在时是否真的覆盖:默认 false —— 导出物用户会手改后贴回,
// 静默盖掉一份改过的文件等于丢人的活。后端默认拒(409),勾上才写。
const overwrite = ref(false);

function fmtBytes(n: number): string {
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + " MiB";
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + " KiB";
  return n + " B";
}

async function load(): Promise<void> {
  busy.value = true;
  err.value = "";
  try {
    const v = await api.memoryLibrary();
    lib.value = v;
    days.value = v.retention_days;
  } catch (e) {
    err.value = String(e);
  } finally {
    busy.value = false;
  }
}

async function prune(): Promise<void> {
  busy.value = true;
  err.value = "";
  try {
    const r = await api.memoryLibraryAct({ action: "prune", days: days.value });
    msg.value = r.message;
    await load();
  } catch (e) {
    err.value = String(e);
  } finally {
    busy.value = false;
  }
}

async function doImport(): Promise<void> {
  const path = importPath.value.trim();
  if (!path) {
    err.value = "填一个 NDJSON 文件路径(mnemo sync export 的产物)";
    return;
  }
  busy.value = true;
  err.value = "";
  try {
    const r = await api.memoryLibraryAct({ action: "import", path });
    msg.value = r.message;
    importPath.value = "";
    await load();
  } catch (e) {
    err.value = String(e);
  } finally {
    busy.value = false;
  }
}

async function doExport(): Promise<void> {
  busy.value = true;
  err.value = "";
  try {
    const r = await api.memoryLibraryAct({
      action: "export",
      path: exportPath.value.trim(),
      overwrite: overwrite.value,
    });
    msg.value = r.message;
    // **不回填**落点:默认名是时间戳,回填后下一次导出必撞已存在;用户自己写的路径保留不动。
  } catch (e) {
    // 409 = 目标已存在:提示里直接说“勾选覆盖后重试”,不用用户去猜
    err.value = String(e);
  } finally {
    busy.value = false;
  }
}

void load();
</script>

<template>
  <section data-sec="memory-library" class="sec">
    <h3 class="h">会话检索库</h3>
    <p class="dim">
      会话事件与<strong>历史语料</strong>（从旧库导入的笔记/事实/页）都在这里，
      路径 <span class="mono">{{ lib?.path || "（未建立）" }}</span
      >。这些内容<b>只</b>用于检索：历史语料是<strong>只读</strong>的，不进上下文、不参与候选与回填。
    </p>
    <div v-if="err" class="serr">{{ err }}</div>
    <p v-if="msg" class="dim ok">{{ msg }}</p>
    <p v-if="lib" class="dim" data-testid="mem-lib-counts">
      <template v-if="lib.exists">
        {{ fmtBytes(lib.size_bytes) }} · 历史语料 {{ lib.notes }} 条笔记／{{ lib.facts }} 条事实／{{
          lib.pages
        }}
        个页
      </template>
      <template v-else> 还没有建立检索库（发过消息、或导入过历史语料之后才会有） </template>
    </p>

    <div class="add-form" data-testid="mem-lib-prune">
      <label class="dim">保留期（天）</label>
      <input v-model.number="days" type="number" min="1" class="inp" :disabled="busy" />
      <button class="btn" :disabled="busy" @click="prune">清理旧会话</button>
      <span class="dim">只删会话检索库里的旧会话，结论层记忆不动</span>
    </div>

    <div class="add-form" data-testid="mem-lib-import">
      <label class="dim">导入</label>
      <input
        v-model="importPath"
        class="inp wide"
        placeholder="mnemo sync export 产出的 NDJSON 文件路径"
        :disabled="busy"
      />
      <button class="btn" :disabled="busy" @click="doImport">导入</button>
      <span class="dim">一次性动作；按内容去重，重复导入不会翻倍</span>
    </div>

    <div class="add-form" data-testid="mem-lib-export">
      <label class="dim">导出</label>
      <input
        v-model="exportPath"
        class="inp wide"
        :placeholder="lib?.default_export_path ? '留空 = ' + lib.default_export_path : '留空 = 数据根内的时间戳文件'"
        :disabled="busy"
      />
      <button class="btn" :disabled="busy" @click="doExport">导出结论层</button>
      <label class="dim" data-testid="mem-lib-export-overwrite" style="display: flex; align-items: center; gap: 4px">
        <input v-model="overwrite" type="checkbox" />
        覆盖已有文件
      </label>
      <span class="dim"
        >留空 = 数据根 <code>exports/</code> 下的新时间戳文件（每次导出换一个，不会撞已存在）。只导 user.md 与
        projects/*.md（不含历史语料）；结论层文件本身不能当导出落点，后端会拒。</span
      >
    </div>

    <div v-if="lib && lib.history.length" class="mem-list" data-testid="mem-lib-history">
      <div v-for="(n, i) in lib.history" :key="'h' + i" class="mem-item">
        <span class="mem-txt dim" :data-tip="n.Text">{{ n.Text }}</span>
        <span class="tag">{{ n.Source }}</span>
        <button class="btn mini" title="从历史语料中删除(只读语料不支持逐条删)" disabled>只读</button>
      </div>
    </div>
  </section>
</template>