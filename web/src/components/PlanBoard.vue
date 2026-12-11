<script setup lang="ts">
// 计划看板（WEB-10）：五列 + 原生 HTML5 拖拽派发（决策 2：不引拖拽库）。
//  - 本组件只表达「拖拽意图」：落点判定走 utils/planBoard 的纯函数，真正的 PATCH、乐观
//    更新与失败回滚由 PlanDetail 做（它持有 plan 详情这一份数据，列表/看板同源、同一轮询）。
//  - 无 assignee 的条目拖到 ready 先弹 agent 选择（与列表页「派发」同一条 PATCH）；done /
//    skipped 落点先弹确认（人工标记是终态操作）。
//  - 拖拽期间 emit('drag-active', true) 让 PlanDetail 暂停轮询覆盖：一次重渲染会把正在
//    拖的卡片换掉，拖拽就断了。
//  - doing / needs_review 两列由服务端驱动，不可拖入（拖动时它们显示禁用态）。
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { t } from '../i18n'
import StatusPill from '../ui/StatusPill.vue'
import StatusGlyph from '../ui/StatusGlyph.vue'
import { statusFamily } from '../utils/statusFamily'
import { usageBadge, verifyClass, verifyLabel } from '../utils/jobOutcome'
import { deliveryStateLabel } from '../utils/delivery'
import {
  BOARD_COLUMNS, allowedMove, boardTracks, columnOf, columnTodos, depsSatisfied, dropTargets,
} from '../utils/planBoard'
import type { BoardColumn, BoardTarget } from '../utils/planBoard'
import { continuationLines } from '../utils/todoContinue'
import type { ContinuationLine } from '../utils/todoContinue'
import { attentionItems } from '../utils/planAttention'
import type { AgentInfo, Job, JobStatus, Todo, TodoStatus } from '../api/types'

const props = defineProps<{
  todos: Todo[]
  // plan.jobs：卡片的用量与 verify 结果只有完整 job 才有（todo.jobs 是轻量投影）。
  jobs: Job[]
  agents: AgentInfo[]
  // 正在写库的 todo id（乐观更新进行中）：该卡片禁拖，避免同一张卡并发两次 PATCH。
  busyIds: Set<string>
}>()

const emit = defineEmits<{
  (e: 'move', payload: { todo: Todo; status: TodoStatus; assignee?: string }): void
  (e: 'drag-active', active: boolean): void
  // 点开卡片 → 右侧详情抽屉（issue gofer-5inz）；拖拽不会触发 click，故两者不打架。
  (e: 'open', todo: Todo): void
}>()

const router = useRouter()

// 列头文案用状态名（与列表页/CLI 同一套词），中文解释放 title —— 看板不发明新术语。
// 状态名与状态族都取自同一张表（issue gofer-qw2g）：列头的图标、颜色与卡片上的
// StatusPill 同源，不给看板另造一套颜色。
const COLUMN_TITLES: Record<BoardColumn, string> = {
  get pending() { return t('plans.board.col.pending') },
  get ready() { return t('plans.board.col.ready') },
  get doing() { return t('plans.board.col.doing') },
  get needs_review() { return t('plans.board.col.needsReview') },
  get done() { return t('plans.board.col.done') },
}

const COLUMN_LABELS: Record<BoardColumn, string> = {
  get pending() { return t('plans.board.label.pending') },
  get ready() { return t('plans.board.label.ready') },
  get doing() { return t('plans.board.label.doing') },
  get needs_review() { return t('plans.board.label.needsReview') },
  get done() { return t('plans.board.label.done') },
}

// 列 → 状态值就是列名（pending / ready / doing / needs_review / done），状态族直接走
// utils/statusFamily（pending/ready 归 queue，doing 归 run，needs_review 归 need，done 归 done）。

// 卡片上的待办状态与列头同一套词（issue gofer-qw2g）：看板里同一状态不出现两种叫法。
const TODO_LABELS: Record<TodoStatus, string> = {
  get pending() { return t('plans.board.label.pending') },
  get ready() { return t('plans.board.label.ready') },
  get doing() { return t('plans.board.label.doing') },
  get done() { return t('plans.board.label.done') },
  get skipped() { return t('plans.board.label.skipped') },
  // 打回改派：这一项已退回，工作在接替项上（卡片压暗、留在 done 列）。
  get revision() { return t('status.revision') },
}

interface CardJob {
  id: string
  status: JobStatus
  usage: string
  verify: string
  verifyCls: string
  // 交付结果：todo.jobs 投影优先，手工绑定的 job 取完整 job 的 delivery 兜底。
  prUrl: string
  deliveryState: string
}

interface BoardCard {
  todo: Todo
  job: CardJob | null
  deps: number
  depsOk: boolean
  depsTitle: string
  manual: boolean
  skipped: boolean
  // 接续信息（gofer-rnp3）：接续自谁 / 为什么没续接 / 谁接走了本项的会话。
  cont: ContinuationLine[]
}

const jobById = computed(() => new Map(props.jobs.map((j) => [j.id, j])))

// 最近一次 job：todo.jobs[0]（服务端新→旧，最多 10 条）；只有手工绑定的 job_id 时按
// plan.jobs 兜底。用量/verify 一律取完整 job（投影里没有），没报数字就整块省略。
function cardJob(t: Todo): CardJob | null {
  const latest = t.jobs && t.jobs.length > 0 ? t.jobs[0] : undefined
  const id = latest ? latest.id : t.job_id ?? ''
  const full = id ? jobById.value.get(id) : undefined
  const status = latest ? latest.status : full?.status
  if (!id || !status) {
    return null
  }
  const u = full?.usage
  return {
    id,
    status,
    usage: (u?.total_tokens ?? 0) > 0 || (u?.cost_usd ?? 0) > 0 ? usageBadge(u) : '',
    verify: verifyLabel(full?.verify),
    verifyCls: verifyClass(full?.verify),
    prUrl: latest?.pr_url || full?.delivery?.pr_url || '',
    deliveryState: latest?.delivery_state || full?.delivery?.state || '',
  }
}

// t 是 i18n 取词函数，入参名叫 todo，别用 t 遮蔽（之前踩过）。
function decorate(todo: Todo): BoardCard {
  const after = todo.after ?? []
  return {
    todo,
    job: cardJob(todo),
    deps: after.length,
    depsOk: depsSatisfied(todo, props.todos),
    depsTitle:
      after.length > 0
        ? t('plans.board.deps', { list: after.map((id) => props.todos.find((x) => x.todo_id === id)?.title ?? id).join('\n') })
        : '',
    manual: todo.auto === false,
    skipped: todo.status === 'skipped' || todo.status === 'revision',
    cont: continuationLines(todo, props.todos),
  }
}

const columns = computed(() =>
  BOARD_COLUMNS.map((key) => ({
    key,
    label: COLUMN_LABELS[key],
    title: COLUMN_TITLES[key],
    family: statusFamily(key),
    cards: columnTodos(props.todos, key).map(decorate),
  })),
)

// 空列收窄（issue gofer-5inz）：宽度轨道按每列卡片数算（空列约普通列三分之一），
// 空出来的宽度归有卡片的列。只在桌面的五列网格上生效，手机一次一列不受影响。
const tracks = computed(() => boardTracks(columns.value.map((c) => c.cards.length)))

// 需关注横条（issue gofer-jlrc ①）：失败 / 超时、派发出错、等回复、交付失败的 todo 仍然留在
// 各自列里（红标签），这里再把它们集中列一遍——派生规则在 utils/planAttention，点一条打开
// 待办详情抽屉（与本组件既有的 open 事件同一条路）。没有条目时整条不渲染。
// 横条与卡片用同一个 job 口径（cardJob：todo.jobs[0]，只有手工绑 job_id 时用 plan.jobs 兜底）：
// 否则手工绑定的条目卡片上有红标签、横条里却看不到。
const attention = computed(() =>
  attentionItems(
    props.todos.map((td) => {
      const job = cardJob(td)
      return {
        ...td,
        jobs: job ? [{ id: job.id, status: job.status, delivery_state: job.deliveryState }] : [],
      }
    }),
  ),
)

// 手机上列放不下五列：一次只显示一列，用列头下面的标签切换（设计稿 §7「计划详情」）。
// 桌面不用这个状态（列头标签 ≤760 才显示）；选中列默认 doing——那是最常看的一列。
const mobileCol = ref<BoardColumn>('doing')

// —— 拖拽 ——
const dragging = ref('')
const dragFrom = ref<BoardColumn>('pending')
const overCol = ref<BoardColumn | ''>('')
const overTarget = ref<BoardTarget | ''>('')

const dragTodo = computed<Todo | null>(
  () => props.todos.find((t) => t.todo_id === dragging.value) ?? null,
)

function targetAllowed(target: BoardTarget): boolean {
  const t = dragTodo.value
  return !!t && allowedMove(dragFrom.value, target, t)
}

function columnAllowed(col: BoardColumn): boolean {
  return dropTargets(col).some((target) => targetAllowed(target))
}

function resetDrag(): void {
  dragging.value = ''
  overCol.value = ''
  overTarget.value = ''
  emit('drag-active', false)
}

function onDragStart(t: Todo, ev: DragEvent): void {
  if (props.busyIds.has(t.todo_id)) {
    ev.preventDefault()
    return
  }
  dragging.value = t.todo_id
  dragFrom.value = columnOf(t)
  overCol.value = ''
  overTarget.value = ''
  emit('drag-active', true)
  if (ev.dataTransfer) {
    ev.dataTransfer.effectAllowed = 'move'
    ev.dataTransfer.setData('text/plain', t.todo_id)
  }
}

// 单落点列（pending/ready）由列体接收：多落点的 done 列交给下面的落点块，故这里只在
// 恰好一个落点时 preventDefault（不 preventDefault = 浏览器判为不可放置）。
function onDragOverCol(col: BoardColumn, ev: DragEvent): void {
  const targets = dropTargets(col)
  if (targets.length !== 1 || !targetAllowed(targets[0])) {
    return
  }
  ev.preventDefault()
  if (ev.dataTransfer) {
    ev.dataTransfer.dropEffect = 'move'
  }
  overCol.value = col
}

function onDropCol(col: BoardColumn, ev: DragEvent): void {
  const targets = dropTargets(col)
  if (targets.length !== 1) {
    return
  }
  ev.preventDefault()
  commit(targets[0])
}

function onDragOverTarget(target: BoardTarget, ev: DragEvent): void {
  if (!targetAllowed(target)) {
    return
  }
  ev.preventDefault()
  if (ev.dataTransfer) {
    ev.dataTransfer.dropEffect = 'move'
  }
  overTarget.value = target
}

function onDropTarget(target: BoardTarget, ev: DragEvent): void {
  ev.preventDefault()
  commit(target)
}

// 落点确认：pending/ready 直接发；ready 且没人认领先选 agent；done/skipped 先弹确认。
function commit(target: BoardTarget): void {
  const t = dragTodo.value
  const from = dragFrom.value
  resetDrag()
  if (!t || !allowedMove(from, target, t)) {
    return
  }
  if (target === 'pending' || target === 'ready') {
    if (target === 'ready' && !t.assignee) {
      pickerTodo.value = t
      pickAgent.value = ''
      return
    }
    emit('move', { todo: t, status: target })
    return
  }
  if (target === 'done' || target === 'skipped') {
    confirmTarget.value = { todo: t, status: target }
  }
}

// —— 两个弹层：选 agent 派发 / 确认人工标记 ——
const pickerTodo = ref<Todo | null>(null)
const pickAgent = ref('')
const confirmTarget = ref<{ todo: Todo; status: 'done' | 'skipped' } | null>(null)

function confirmPick(): void {
  const t = pickerTodo.value
  const agent = pickAgent.value.trim()
  if (!t || !agent) {
    return
  }
  pickerTodo.value = null
  emit('move', { todo: t, status: 'ready', assignee: agent })
}

function confirmMark(): void {
  const c = confirmTarget.value
  if (!c) {
    return
  }
  confirmTarget.value = null
  emit('move', { todo: c.todo, status: c.status })
}

function openJob(id: string): void {
  void router.push(`/jobs/${encodeURIComponent(id)}`)
}

function shortId(id: string): string {
  return id.length > 14 ? `…${id.slice(-10)}` : id
}
</script>

<template>
  <div class="board-wrap">
    <!-- 手机（≤760）：一次一列，列头上面是切列的标签（带卡片数）。桌面隐藏。 -->
    <div class="col-tabs mono" role="tablist">
      <button
        v-for="c in columns"
        :key="c.key"
        class="col-tab"
        :class="[`k-${c.family}`, { 'col-tab--on': mobileCol === c.key }]"
        type="button"
        role="tab"
        :aria-selected="mobileCol === c.key"
        :data-col="c.key"
        @click="mobileCol = c.key"
      >
        <StatusGlyph :family="c.family" :size="13" />
        <span class="col-tab-name">{{ c.label }}</span>
        <span class="col-tab-count">{{ c.cards.length }}</span>
      </button>
    </div>
    <!-- 需关注横条（issue gofer-jlrc ①）：失败 / 超时、派发出错、等回复、交付失败的 todo 集中在
         列头之上，点一条打开待办详情。没有条目时整条不占位。手机同样显示（先看这条再切列）。 -->
    <div v-if="attention.length > 0" class="attention" data-test="plan-attention">
      <span class="attention-head mono" :title="t('plans.board.attention.titleHint')">
        {{ t('plans.board.attention.title', { n: attention.length }) }}
      </span>
      <button
        v-for="item in attention"
        :key="item.todo.todo_id"
        class="attention-item mono"
        :class="`attention-item--${item.kind}`"
        type="button"
        :title="item.todo.title"
        :data-kind="item.kind"
        :data-todo="item.todo.todo_id"
        @click="emit('open', item.todo)"
      >
        <span class="attention-kind">{{ t(`plans.board.attention.kind.${item.kind}`) }}</span>
        <span class="attention-name">{{ item.todo.title }}</span>
      </button>
    </div>
    <div class="board" data-test="plan-board" :style="{ '--board-tracks': tracks }">
      <section
        v-for="c in columns"
        :key="c.key"
        class="col"
        :class="{
          'col--active': mobileCol === c.key,
          'col--disabled': dragging !== '' && !columnAllowed(c.key),
          'col--empty': c.cards.length === 0,
          'col--over':
            overCol === c.key ||
            (overTarget !== '' && dropTargets(c.key).includes(overTarget)),
        }"
        :data-col-count="c.cards.length"
      >
        <header class="col-head mono" :class="`k-${c.family}`" :title="c.title">
          <StatusGlyph :family="c.family" :size="13" />
          <span class="col-name">{{ c.label }}</span>
          <span class="col-count">{{ c.cards.length }}</span>
        </header>
        <div
          class="col-body"
          @dragover="onDragOverCol(c.key, $event)"
          @drop="onDropCol(c.key, $event)"
        >
          <!-- done 列两个落点（完成 / 跳过）：拖拽时才出现，点哪儿决定 PATCH 哪个 status。 -->
          <div
            v-if="dragging !== '' && dropTargets(c.key).length > 1"
            class="zones"
          >
            <div
              v-for="z in dropTargets(c.key)"
              :key="z"
              class="zone mono"
              :class="{ 'zone--over': overTarget === z }"
              @dragover.stop="onDragOverTarget(z, $event)"
              @drop.stop="onDropTarget(z, $event)"
            >
              {{ z }}
            </div>
          </div>
          <article
            v-for="card in c.cards"
            :key="card.todo.todo_id"
            class="card"
            :class="{
              'card--dragging': dragging === card.todo.todo_id,
              'card--busy': busyIds.has(card.todo.todo_id),
              'card--skipped': card.skipped,
            }"
            draggable="true"
            :title="t('plans.board.openDetail')"
            @dragstart="onDragStart(card.todo, $event)"
            @dragend="resetDrag"
            @click="emit('open', card.todo)"
          >
            <div class="card-top">
              <span class="card-title" :title="card.todo.title">{{ card.todo.title }}</span>
              <span class="card-flags">
                <span
                  v-if="card.deps > 0"
                  class="dep mono"
                  :class="{ 'dep--ok': card.depsOk }"
                  :title="card.depsTitle"
                >
                  ⛓ {{ card.deps }}
                </span>
                <span
                  v-if="card.manual"
                  class="manual mono"
                  :title="t('plans.board.manualTitle')"
                >
                  {{ t('plans.board.manual') }}
                </span>
              </span>
            </div>
            <div class="card-meta mono">
              <!-- 卡片也带状态 pill（issue gofer-qw2g）：看板列头虽已分组，但跳过、待验收、
                   失败这类状态光靠颜色分不出，字形 + 文字在所有列里都一致。 -->
              <StatusPill :status="card.todo.status" :label="TODO_LABELS[card.todo.status]" />
              <span class="assignee" :class="{ 'assignee--none': !card.todo.assignee }">
                {{ card.todo.assignee || t('plans.board.unassigned') }}
              </span>
              <template v-if="card.job">
                <StatusPill :status="card.job.status" />
                <button
                  class="chip mono"
                  type="button"
                  :title="t('plans.board.openJob', { id: card.job.id })"
                  @click.stop="openJob(card.job.id)"
                >
                  {{ shortId(card.job.id) }} &rarr;
                </button>
                <span
                  v-if="card.job.verify"
                  class="verify mono"
                  :class="card.job.verifyCls"
                  :title="t('plans.board.verifyTitle', { step: card.job.verify })"
                >
                  {{ card.job.verify }}
                </span>
                <a
                  v-if="card.job.prUrl"
                  class="chip mono"
                  :href="card.job.prUrl"
                  target="_blank"
                  rel="noopener noreferrer"
                  draggable="false"
                  @click.stop
                  :title="`PR · ${deliveryStateLabel(card.job.deliveryState) || '-'}`"
                >
                  PR &#8599;
                </a>
                <span
                  v-if="card.job.deliveryState === 'failed'"
                  class="delivery-failed mono"
                  :title="t('plans.board.deliveryFailedTitle')"
                >
                  {{ t('plans.board.deliveryFailed') }}
                </span>
              </template>
            </div>
            <div v-if="card.cont.length > 0" class="card-cont mono">
              <p
                v-for="line in card.cont"
                :key="line.kind"
                :class="`card-cont--${line.kind}`"
              >
                {{ line.text }}
              </p>
            </div>
            <div v-if="card.job && card.job.usage" class="card-usage mono">
              {{ card.job.usage }}
            </div>
            <p v-if="card.todo.dispatch_error" class="card-error mono">
              {{ t('plans.board.dispatchError', { error: card.todo.dispatch_error }) }}
            </p>
            <RouterLink v-if="c.key === 'needs_review'" class="card-link mono" to="/review">
              {{ t('plans.board.goReview') }} &rarr;
            </RouterLink>
          </article>
          <div v-if="c.cards.length === 0" class="col-empty mono" :title="t('plans.board.emptyColumn')">
            {{ t('plans.board.emptyColumn') }}
          </div>
        </div>
      </section>
    </div>

    <!-- 没 assignee 的条目拖到 ready：先选 agent，再和 status=ready 一起 PATCH。 -->
    <div v-if="pickerTodo" class="modal-backdrop" @click.self="pickerTodo = null">
      <div class="modal mono">
        <p class="modal-title">{{ t('plans.board.pickTitle', { title: pickerTodo.title }) }}</p>
        <select v-if="agents.length > 0" v-model="pickAgent" class="modal-input mono">
          <option v-for="a in agents" :key="a.key" :value="a.key">{{ a.key }} · {{ a.type }}</option>
        </select>
        <input
          v-else
          v-model="pickAgent"
          class="modal-input mono"
          :placeholder="t('plans.board.pickPlaceholder')"
        />
        <div class="modal-actions">
          <button
            class="op-btn mono"
            type="button"
            :disabled="!pickAgent.trim()"
            @click="confirmPick"
          >
            {{ t('plans.board.pickConfirm') }}
          </button>
          <button class="op-btn mono" type="button" @click="pickerTodo = null">{{ t('plans.board.cancel') }}</button>
        </div>
      </div>
    </div>

    <!-- 人工标记 done/skipped 是终态操作：先确认再 PATCH。 -->
    <div v-if="confirmTarget" class="modal-backdrop" @click.self="confirmTarget = null">
      <div class="modal mono">
        <p class="modal-title">
          {{ t('plans.board.markTitle', { title: confirmTarget.todo.title, status: confirmTarget.status }) }}
        </p>
        <div class="modal-actions">
          <button class="op-btn mono" type="button" @click="confirmMark">{{ t('plans.board.confirm') }}</button>
          <button class="op-btn mono" type="button" @click="confirmTarget = null">{{ t('plans.board.cancel') }}</button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* 手机切列标签：>760 不显示，桌面五列并排。 */
.col-tabs {
  display: none;
}
/* 需关注横条（issue gofer-jlrc ①）：列头之上一条可换行的横条，按原因着色（失败 / 派发失败 /
   交付失败用 fail，等回复用 run）。每条是一个按钮：点开待办详情。 */
.attention {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: 8px;
  padding: 6px 8px;
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  background: var(--surface);
}
.attention-head {
  color: var(--fail);
  font-size: 11px;
  letter-spacing: 0.06em;
}
.attention-item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  max-width: 260px;
  padding: 2px 8px;
  background: transparent;
  color: var(--ink-2);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  font-size: 11px;
}
.attention-item:hover {
  border-color: var(--accent);
  color: var(--ink);
}
.attention-kind {
  color: var(--fail);
  flex: none;
}
/* 等回复不是失败：用 run 色，别把「在等我」和其他出错混成一片红。 */
.attention-item--awaiting_input .attention-kind {
  color: var(--run);
}
.attention-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* ≤940px 横向滚动：列有 220px 最小宽，容器放不下就滚（不压缩卡片）。
   宽度轨道由 boardTracks 按每列卡片数给出：空列约普通列三分之一（issue gofer-5inz）。 */
.board {
  display: grid;
  grid-template-columns: var(--board-tracks, repeat(5, minmax(220px, 1fr)));
  gap: 10px;
  overflow-x: auto;
  padding-bottom: 4px;
}
.col {
  display: flex;
  flex-direction: column;
  min-width: 0;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  background: var(--surface);
}
/* 拖动时不允许落下的列（doing/needs_review，或规则不允许的转移）：压暗 + 禁放光标。 */
.col--disabled {
  opacity: 0.5;
}
.col--over {
  border-color: var(--accent);
  box-shadow: inset 0 0 0 1px var(--accent);
}
/* 手机：一次一列（列头标签切换），不再横向滚动五列。 */
@media (max-width: 760px) {
  .col-tabs {
    display: flex;
    gap: var(--s1);
    margin-bottom: var(--s2);
    overflow-x: auto;
    scrollbar-width: none;
  }
  .col-tabs::-webkit-scrollbar {
    display: none;
  }
  .col-tab {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: var(--s1);
    min-height: 40px;
    padding: 0 var(--s3);
    background: none;
    border: 1px solid var(--line);
    border-radius: var(--r-chip, 999px);
    color: var(--ink-3);
    font: inherit;
    font-size: var(--fs-sm);
    cursor: pointer;
  }
  .col-tab--on {
    color: var(--ink);
    border-color: var(--accent);
  }
  .col-tab-name {
    color: var(--ink);
  }
  .col-tab-count {
    color: var(--ink-2);
    font-variant-numeric: tabular-nums;
  }
  /* 手机横条：条目放大到可点（设计稿 §6.3 的 40px 目标）。 */
  .attention-item {
    min-height: 40px;
  }
  .board {
    display: block;
    overflow-x: visible;
  }
  .col {
    display: none;
  }
  .col--active {
    display: flex;
  }
}
.col-head {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--line);
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.06em;
}
/* 列名与列头图标同源（issue gofer-qw2g）：图标跟随 .k-<族> 的 --c，列名保持正文色。 */
.col-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink);
}
.col-count {
  color: var(--ink);
}
.col-body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 8px;
  padding: 8px;
  min-height: 60px;
}
.col-empty {
  color: var(--ink-3);
  font-size: 12px;
  text-align: center;
  padding: 6px 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* 空列（0 张卡）收窄（issue gofer-5inz）：提示与空态文字截断，两个落点也不再并排
   （窄列放不下两格）。列名照旧显示（issue gofer-x8lu：只看图标与 0 分不出是「就绪」还是
   「待验收」）；列窄，列名折行而不是整块收起。手机不受影响（一次一列、列头标签另有一套）。 */
@media (min-width: 761px) {
  .col--empty .col-name {
    white-space: normal;
    overflow-wrap: anywhere;
  }
  .col--empty .col-body {
    padding: 8px 4px;
  }
}
.col--empty .zones {
  grid-template-columns: 1fr;
}
.zones {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}
.zone {
  border: 1px dashed var(--line);
  border-radius: var(--r-chip);
  padding: 8px 0;
  text-align: center;
  color: var(--ink-3);
  font-size: 11px;
}
.zone--over {
  border-color: var(--accent);
  color: var(--accent);
}
.card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  background: var(--sunken);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  cursor: grab;
}
.card--dragging {
  opacity: 0.45;
}
.card--busy {
  cursor: progress;
}
/* skipped / revision 归 done 列尾：压暗表示"没干活但算了结" / "已退回，工作在接替项上"。 */
.card--skipped {
  opacity: 0.6;
}
.card-top {
  display: flex;
  align-items: flex-start;
  gap: 6px;
}
.card-title {
  color: var(--ink);
  font-size: 13px;
  word-break: break-word;
  flex: 1;
  min-width: 0;
}
.card-flags {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex: none;
}
.dep {
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 0 5px;
  font-size: 11px;
}
/* 依赖全部满足 = 绿（这一项到点了）；否则灰（还在等）。 */
.dep--ok {
  color: var(--done);
  border-color: var(--done);
}
.manual {
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 0 5px;
  font-size: 11px;
}
.card-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 11px;
}
.assignee {
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 1px 6px;
}
.assignee--none {
  color: var(--ink-3);
}
.chip {
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 1px 6px;
  font-size: 11px;
}
.chip:hover {
  border-color: var(--accent);
}
.verify {
  font-size: 11px;
}
.verify--ok {
  color: var(--done);
}
.verify--bad {
  color: var(--fail);
}
.verify--skip {
  color: var(--ink-3);
}
a.chip {
  text-decoration: none;
}
.delivery-failed {
  color: var(--fail);
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  padding: 1px 6px;
  font-size: 11px;
  white-space: nowrap;
}
.card-usage {
  color: var(--ink);
  font-size: 11px;
}
/* 接续信息（gofer-rnp3）：卡片底部一小段；「未接续」是退回新会话的提醒，用 run 色。 */
.card-cont {
  color: var(--ink-3);
  font-size: 11px;
  word-break: break-word;
}
.card-cont p {
  margin: 0;
}
.card-cont--note {
  color: var(--run);
}
.card-error {
  margin: 0;
  color: var(--fail);
  font-size: 11px;
  word-break: break-word;
}
.card-link {
  color: var(--accent);
  font-size: 11px;
}
.modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.45);
}
.modal {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 320px;
  max-width: 90vw;
  padding: 14px;
  background: var(--surface);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
}
.modal-title {
  margin: 0;
  color: var(--ink);
  font-size: 13px;
  word-break: break-word;
}
.modal-input {
  background: var(--sunken);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 6px 8px;
  font-size: 12px;
  outline: none;
}
.modal-input:focus {
  border-color: var(--accent);
}
.modal-actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}
.op-btn {
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 4px 10px;
  font-size: 12px;
}
.op-btn:hover:not(:disabled) {
  border-color: var(--accent);
}
.op-btn:disabled {
  opacity: 0.55;
  cursor: default;
}
</style>
