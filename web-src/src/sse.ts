// SSE 消费者:帧流 → 渲染模型。语义对齐 tui 会话流(用户/助手/工具行 + meta)。
// 历史重放与实时帧共用同一消费引擎(chunk 拼 pending、assistant/message 落定)。
import type { AttachmentInfo, SessionEvent, ToolCall, ToolProgress, ToolResult, UsageEvent, LLMStreamDelta } from './types'

export interface ToolRow {
  id: string
  name: string
  args: string // 参数摘要(JSON 关键字段;解析失败截断原样)
  status: 'called' | 'ok' | 'err'
  result: string // 结果摘要(截断)
  full: string // 全文(折叠展开)
  summary?: string // 宿主算好的一行人话摘要(2026-10-20 B1;缺失 = 旧日志/未知工具)
  live?: string // 工具执行中的实时输出(2026-10-20 C1;瞬时,工具结束后不再更新)
  startedAt?: number // 工具调用的开始时刻(ms epoch;2026-10-20 C2a:运行中实时耗时)
  offloadId?: string // 原文缓存 id(P2-2a;空 = 没落盘):行尾「取回原文」用它调 tool_result_page
}

export interface Msg {
  kind: 'user' | 'assistant' | 'tool' | 'meta'
  text: string
  /** tool:工具名(工具结果渲染器按它匹配;与 text 里的展示文案解耦 —— 别从文案反解)。 */
  name?: string
  /** tool:参数摘要(与工具行同一个值;渲染器要原参数请自己从 full 里读)。 */
  args?: string
  full?: string // tool:全文;assistant:无
  summary?: string // tool:一行人话摘要(宿主算好;缺失 ⇒ 展示层回退到截断全文)
  tools?: ToolRow[] // assistant 携带的工具调用(落定时的快照)
  atts?: AttachmentInfo[] // user:附件(图片预览/文件引用)
  think?: string // assistant:本轮的思维/推理过程(与最终答复分开渲染)
  offloadId?: string // tool:原文缓存 id(有它才给「取回原文」入口)
  seq: number // 会话事件 Seq(重放/渲染定位)
  ts: string
  err?: boolean
}

// Cursor 渲染游标(重建流时续接:仅展示新建帧)
// S-P1-2 窗口状态:from = 已加载的最老**事件** Seq(上滚分页游标);hasMore = 服务端/本地
// 是否还有更早事件;trimmed = 本次连接已折叠的消息条数(贴底阅读时裁剪头部,避免长会话
// DOM/内存随会话长度线性增长)。三者共同描述「当前窗口」,视图须据此标注口径而非谎报全量。
export interface StreamModel {
  msgs: Msg[]
  pending: string // 进行中 assistant 文本(chunk 增量)
  pendingThink: string // 进行中 assistant 思维增量(与 pending 分开,渲染上也要分开)
  pendingTool?: ToolRow // 进行中工具(等待 result)
  step: number
  from: number
  hasMore: boolean
  trimmed: number
}

export function newModel(): StreamModel {
  return { msgs: [], pending: '', pendingThink: '', step: 0, from: 0, hasMore: false, trimmed: 0 }
}

// 一批事件 → 消息(一次性、独立模型)。用于 S-P1-2 上滚分页:必须整页喂进 consume,
// 因为助手消息的工具行要靠**后续** tool/result 事件回填,逐事件拼会丢工具行。
export function msgsOfEvents(events: SessionEvent[]): Msg[] {
  const m = newModel()
  for (const ev of events) consume(m, ev)
  return m.msgs
}

// 工具参数摘要:JSON 对象取键值对截断;非 JSON 截断原样
export function argsSummary(raw: string): string {
  try {
    const o = JSON.parse(raw) as Record<string, unknown>
    const parts = Object.entries(o).slice(0, 3).map(([k, v]) => `${k}=${strOf(v)}`)
    let s = parts.join(' ')
    if (s.length > 80) s = s.slice(0, 80) + '…'
    return s
  } catch {
    let s = raw
    if (s.length > 80) s = s.slice(0, 80) + '…'
    return s
  }
}
function strOf(v: unknown): string {
  if (typeof v === 'string') {
    return v.length > 30 ? v.slice(0, 30) + '…' : v
  }
  return JSON.stringify(v) ?? ''
}
export function resultSummary(raw: string): { text: string; full: string } {
  if (raw.length <= 400) return { text: raw, full: raw }
  return { text: raw.slice(0, 400) + '\n…', full: raw }
}

// —— 思考分隔标签清理 ——
// 部分 OpenAI 兼容网关把 ` thinking`/`<｜end▁of▁thinking｜>` 分隔标签漏进正文或推理增量:思考一结束,
// 回答里会顶出一行 `</think>`。标签是协议残留、不是内容,渲染前在**边界**剥掉。
// 只认这三种成对标签,只在开头/结尾处理,不做全文替换 —— 正文里正常讨论 `</think>` 时不该被改。
const THINK_TAGS = ['<think>', '<thinking>', '<reasoning>', '</think>', '</thinking>', '</reasoning>']
const CLOSE_TAGS = ['</think>', '</thinking>', '</reasoning>']

// stripLeadingTags 掐掉开头连续的思考标签。`</thi` 这种**只到一半**的闭标签也不先露出来:
// 流式增量会把标签拆成两个 chunk,不处理就会闪一下。
function stripLeadingTags(s: string): string {
  let stripped = false
  for (;;) {
    const t = s.replace(/^\s+/, '')
    const full = THINK_TAGS.find((x) => t.toLowerCase().startsWith(x))
    if (full) {
      s = t.slice(full.length)
      stripped = true
      continue
    }
    const partial = t.startsWith('</') && CLOSE_TAGS.some((x) => x.startsWith(t.toLowerCase()))
    if (partial) return ''
    // 标签前后的空行/缩进是分隔符的伴生物,不是正文:剥过标签就一并去掉。
    return stripped ? t : s
  }
}

// stripTrailingCloseTags 掐掉结尾的闭标签,含流式中只到一半的形态。
function stripTrailingCloseTags(s: string): string {
  for (;;) {
    const t = s.replace(/\s+$/, '')
    const full = CLOSE_TAGS.find((x) => t.toLowerCase().endsWith(x))
    if (full) {
      s = t.slice(0, t.length - full.length)
      continue
    }
    let cut = 0
    for (let k = 2; k < 16 && k <= t.length; k++) {
      const tail = t.slice(t.length - k).toLowerCase()
      if (tail.startsWith('</') && CLOSE_TAGS.some((x) => x.startsWith(tail))) {
        cut = k
        break
      }
    }
    return cut ? t.slice(0, t.length - cut) : s
  }
}

// cleanThink 思维块文本(掐头去尾)。
export function cleanThink(s: string): string {
  return s ? stripTrailingCloseTags(stripLeadingTags(s)) : s
}

// cleanAnswer 已落定/流式中的回答正文:标签漏在开头(`</think>` 顶一行)是唯一见过的形态。
export function cleanAnswer(s: string): string {
  return s ? stripLeadingTags(s) : s
}

// consume 处理一帧会话事件(SSE 顺序保证;重放与实时共用)
export function consume(m: StreamModel, ev: SessionEvent): void {
  const kind = ev.Kind
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const p = ev.Payload as any
  switch (kind) {
    case 'user/message': {
      const um = p as { Content: string; Attachments?: AttachmentInfo[] }
      m.msgs.push({ kind: 'user', text: um.Content ?? '', atts: um.Attachments ?? [], seq: ev.Seq, ts: ev.TS })
      break
    }
    case 'assistant/chunk': {
      const d = p as LLMStreamDelta
      if (d.Delta) m.pending += d.Delta
      // 思维增量单独累积:与正文混在一起就看不出哪段是「想」哪段是「答」。
      if (d.Thinking) m.pendingThink += d.Thinking
      if (d.ToolCallID) {
        // 工具调用增量归并(流式参数;实时下常与 message 落定重叠,保守归并即可)
        if (!m.pendingTool || m.pendingTool.id !== d.ToolCallID) {
          m.pendingTool = {
            id: d.ToolCallID,
            name: d.ToolCallName ?? '',
            args: d.ToolCallArgs ?? '',
            status: 'called',
            result: '',
            full: '',
            startedAt: Date.now(), // C2a:运行中实时耗时的起点
          }
        } else {
          m.pendingTool.name += d.ToolCallName ?? ''
          m.pendingTool.args += d.ToolCallArgs ?? ''
        }
      }
      break
    }
    case 'assistant/message': {
      const am = p as { Content: string; ToolCalls: ToolCall[] }
      const text = cleanAnswer(am.Content || m.pending)
      const think = cleanThink(m.pendingThink)
      const tools: ToolRow[] = (am.ToolCalls ?? []).map((c) => m.pendingTool && m.pendingTool.id === c.ID ? m.pendingTool : ({ id: c.ID, name: c.Name, args: argsSummary(c.Arguments), status: 'called', result: '', full: '' }))
      // 已落定的叫工具行保持结果;新条目挂到 assistant 消息
      m.pending = ''
      m.pendingThink = ''
      m.pendingTool = undefined
      m.msgs.push({ kind: 'assistant', text, think: think || undefined, tools, seq: ev.Seq, ts: ev.TS })
      break
    }
    case 'tool/call': {
      const tc = p as ToolCall
      const row: ToolRow = {
        id: tc.ID,
        name: tc.Name,
        args: argsSummary(tc.Arguments),
        status: 'called',
        result: '',
        full: '',
        startedAt: Date.now(), // C2a:运行中实时耗时的起点
      }
      m.pendingTool = row
      break
    }
    case 'tool/result': {
      const tr = p as ToolResult
      if (!m.pendingTool || m.pendingTool.id !== tr.CallID) {
        // 结果帧先于调用帧到达(异常流):补条挂起行,防丢结果
        m.pendingTool = { id: tr.CallID, name: tr.Name, args: '', status: 'called', result: '', full: '' }
      }
      const row = m.pendingTool!
      row.status = tr.Error || tr.SummaryErr ? 'err' : 'ok'
      if (tr.Error) {
        row.status = 'err'
        row.result = tr.Error
        row.full = tr.Error
      } else {
        const { text, full } = resultSummary(tr.Content ?? '')
        // 宿主算好的一行人话摘要(2026-10-20 B1):有它就用它 ——
        // 直接截断 JSON 显示等于给用户看开销而不是结论
        // (file_read 会显示成 `{"content":"package main…`)。
        row.summary = tr.Summary
        row.offloadId = tr.OffloadID
        row.result = tr.Summary || text
        // 展开全文读**原文**(2026-10-23 分流):Content 是被宿主瘦身过的模型视图,
        // 拿它当"全文"会让「展开」展开出一份同样残缺的东西 —— 那是最坏的一种假全。
        row.full = tr.Data && tr.Data.length > full.length ? tr.Data : full
      }
      const mark = row.status === 'err' ? '✗' : '✓'
      m.msgs.push({
        kind: 'tool',
        name: row.name,
        args: row.args,
        text: `${mark} ${row.name} ${row.args}`.trim(),
        summary: row.summary,
        full: row.full,
        offloadId: row.offloadId,
        seq: ev.Seq,
        ts: ev.TS,
        err: row.status === 'err',
      })
      // 同步更新对应 assistant 消息内的工具快照(若其 tools 仍指向该行)
      const lastAs = m.msgs[m.msgs.length - 2]
      if (lastAs && lastAs.tools) {
        const t = lastAs.tools.find((x) => x.id === tr.CallID)
        if (t) Object.assign(t, row)
      }
      m.pendingTool = undefined
      break
    }
    case 'tool/progress': {
      // C1:工具执行中的增量输出 —— 归位到「正在跑」的那一行(pendingTool)。
      //
      // 为什么只贴 pendingTool:它是**瞬时**过程(不落盘),工具结束后界面上留下的
      // 是结论行(✓ 摘要 + 可展开全文)。贴到已完成的消息行上反而会让人误以为
      // 那一行的结论被改写了。
      const tp = p as ToolProgress
      if (!tp || !tp.Chunk) break
      const row = m.pendingTool
      if (!row || row.id !== tp.CallID) break // 找不到对应调用(未登记/已结束)⇒ 丢弃
      row.live = trimLive((row.live ?? '') + tp.Chunk)
      break
    }
    case 'session/summary': {
      // 载荷有两种形态:新形态是结构体 {text, until, source}(2026-10-21 批次 E),
      // 旧日志是纯字符串。两形态都要认 —— 认错就是“[object Object]”。
      const raw = p as { text?: string; Summary?: string } | string | null
      const s =
        typeof raw === 'string'
          ? raw
          : (raw?.text ?? raw?.Summary ?? '')
      const txt = typeof s === 'string' ? s : ''
      if (!txt) break
      m.msgs.push({ kind: 'meta', text: `(滚动摘要) ${txt.slice(0, 120)}…`, seq: ev.Seq, ts: ev.TS })
      break
    }
    case 'role/switch': {
      // 切角色不换会话(R-3):同一份流里会共存多个人格的产出 —— 在流里显式标出切换点,
      // 否则重看会话时根本看不出某段话属于哪个人格。Name 是切换当时的快照(角色可能已被改名/删)。
      const r = p as { ID?: string; Name?: string }
      m.msgs.push({
        kind: 'meta',
        text: r.ID ? `⌘ 角色切换：${r.Name || r.ID}` : '⌘ 角色切换：默认（基线）',
        seq: ev.Seq,
        ts: ev.TS,
      })
      break
    }
    case 'branch/note': {
      // C4 写侧(2026-10-24):从分支切回祖先会话时,宿主往本会话追加一条分支备注。
      // 它在模型上下文里是 system 说明(见 host-session-log 的投影),界面上应如实可见 ——
      // 否则用户会疑惑“模型怎么突然提起这个会话里没说过的事”。没有 text = 不渲染。
      const b = p as { from?: string; from_name?: string; text?: string }
      if (!b?.text) break
      const nm = b.from_name || b.from || ''
      m.msgs.push({
        kind: 'meta',
        text: nm ? `↩ 分支「${nm}」：${b.text}` : `↩ 分支：${b.text}`,
        seq: ev.Seq,
        ts: ev.TS,
      })
      break
    }
    case 'turn/end': {
      const why = typeof p === 'string' ? p : 'done'
      if (why === 'cancelled') {
        m.msgs.push({ kind: 'meta', text: '⟳ 回合已取消', seq: ev.Seq, ts: ev.TS, err: true })
      }
      break
    }
    // step/start、step/end、turn/start、session/usage:过程帧(运行指示由 status 帧承担)
    default:
      break
  }
}

// 实时输出限长(与 TUI 侧 trimLive 同口径):只保留尾部若干行/字符。
//
// 为什么限长:工具可能连续输出几 MB(日志 tail、构建产物清单)。全量留着
// ⇒ 每次重渲染都要处理几 MB 文本,界面直接卡住。只留尾巴 = 看得到「还在动」。
const LIVE_MAX_LINES = 20
const LIVE_MAX_CHARS = 4000

export function trimLive(text: string): string {
  if (!text) return ''
  const lines = text.split('\n')
  let out = lines.length > LIVE_MAX_LINES ? lines.slice(lines.length - LIVE_MAX_LINES).join('\n') : text
  if (out.length > LIVE_MAX_CHARS) out = out.slice(out.length - LIVE_MAX_CHARS)
  return out
}

// Usage 刷新需求(收到 usage 事件后调用方拉 /api/state 更新状态栏)
export function isUsage(ev: SessionEvent): boolean {
  void (ev as { Payload: UsageEvent })
  return ev.Kind === 'session/usage'
}
