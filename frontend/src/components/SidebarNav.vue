<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'

export interface SidebarChild {
  path: string
  icon: string
  label: string
  badge?: number
}

export interface SidebarItem {
  key: string
  icon: string
  label: string
  path?: string
  children?: SidebarChild[]
}

const props = defineProps<{
  items: SidebarItem[]
  collapsed: boolean
  activePath: string
}>()

const emit = defineEmits<{ navigate: [path: string] }>()

const ORDER_KEY = 'layout.sidebarOrder'

function loadOrder(): string[] {
  try {
    const raw = localStorage.getItem(ORDER_KEY)
    if (!raw) return []
    const arr: unknown = JSON.parse(raw)
    return Array.isArray(arr) ? arr.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

const order = ref<string[]>(loadOrder())
// 拖拽过程中临时持有的顺序，未投放（dragend）时归位。
const working = ref<SidebarItem[] | null>(null)

const displayed = computed<SidebarItem[]>(() => {
  if (working.value) return working.value
  const map = new Map(order.value.map((k, i) => [k, i]))
  return [...props.items].sort(
    (a, b) => (map.get(a.key) ?? Number.MAX_SAFE_INTEGER) - (map.get(b.key) ?? Number.MAX_SAFE_INTEGER),
  )
})

// ── 手风琴：同一时间只展开一组 ──
const openGroup = ref('')

// ── 滑动式选中指示器 ──
const navRef = ref<HTMLElement | null>(null)
const titleRefs = ref<Record<string, HTMLElement>>({})
const childRefs = ref<Record<string, HTMLElement>>({})
const ind = reactive({ top: 0, height: 0, opacity: 0 })

function setTitleRef(key: string, el: unknown) {
  const node = el as HTMLElement | null
  if (node) titleRefs.value[key] = node
  else delete titleRefs.value[key]
}

function setChildRef(path: string, el: unknown) {
  const node = el as HTMLElement | null
  if (node) childRefs.value[path] = node
  else delete childRefs.value[path]
}

function findActiveEl(): HTMLElement | null {
  for (const item of displayed.value) {
    if (item.path && item.path === props.activePath) return titleRefs.value[item.key] ?? null
    if (item.children) {
      for (const c of item.children) {
        if (c.path === props.activePath) {
          if (openGroup.value === item.key && !props.collapsed) return childRefs.value[c.path] ?? null
          return titleRefs.value[item.key] ?? null
        }
      }
    }
  }
  return null
}

function updateIndicator() {
  const el = findActiveEl()
  if (!el) {
    ind.opacity = 0
    return
  }
  ind.top = el.offsetTop
  ind.height = el.offsetHeight
  ind.opacity = 1
}

let rafId = 0

function scheduleIndicator() {
  cancelAnimationFrame(rafId)
  const start = performance.now()
  const tick = () => {
    updateIndicator()
    // 手风琴展开/收起有 0.28s 高度过渡，期间行位置持续变化；
    // 持续跟踪测量到动画结束，避免指示器停在动画中途的位置。
    if (performance.now() - start < 360) rafId = requestAnimationFrame(tick)
  }
  rafId = requestAnimationFrame(tick)
}

watch(
  () => [props.activePath, props.collapsed, openGroup.value, props.items],
  () => scheduleIndicator(),
)
watch(displayed, scheduleIndicator)

watch(
  () => props.collapsed,
  (v) => {
    if (v) {
      openGroup.value = ''
      closeFlyout()
    } else {
      syncOpenGroup()
    }
    scheduleIndicator()
  },
)

// 当前路由属于某个分组时，自动展开该分组（手风琴互斥），保证高亮子项可见。
function syncOpenGroup() {
  if (props.collapsed) return
  const group = displayed.value.find((g) => g.children?.some((c) => c.path === props.activePath))
  if (group) {
    openGroup.value = group.key
    scheduleIndicator()
  }
}

watch(() => props.activePath, syncOpenGroup)

// ── 导航 ──
function onLeafClick(path?: string) {
  if (!path) return
  closeFlyout()
  emit('navigate', path)
}

function isGroupActive(item: SidebarItem): boolean {
  if (!item.children) return false
  const hasActive = item.children.some((c) => c.path === props.activePath)
  return hasActive && (openGroup.value !== item.key || props.collapsed)
}

// 分组标题上的待办角标：把子项（如「审批中心」）的数量上浮到一级菜单。
// 收起 / 未展开时也能看到有没有待办，不必先展开分组才知道。
function groupBadge(item: SidebarItem): number {
  let n = 0
  for (const child of item.children ?? []) n += child.badge ?? 0
  return n
}

function onGroupTitleClick(item: SidebarItem) {
  if (props.collapsed) {
    toggleFlyout(item)
    return
  }
  const opening = openGroup.value !== item.key
  openGroup.value = opening ? item.key : ''
  scheduleIndicator()
  // 分组标题也是入口：展开时直接进入该组第一个页面。
  // 之前只展开不导航，用户点「智能运维」后页面还停在别的菜单上，看起来像高亮跑偏了。
  const first = item.children?.[0]
  if (opening && first && first.path !== props.activePath) {
    closeFlyout()
    emit('navigate', first.path)
  }
}

// ── 菜单拖拽排序（仅展开态，顶层菜单项） ──
const dragIndex = ref(-1)
const draggingKey = ref('')
const dropped = ref(false)

function onDragStart(i: number, item: SidebarItem, e: DragEvent) {
  if (props.collapsed) return
  dragIndex.value = i
  draggingKey.value = item.key
  dropped.value = false
  working.value = [...displayed.value]
  if (e.dataTransfer) {
    e.dataTransfer.effectAllowed = 'move'
    e.dataTransfer.setData('text/plain', item.key)
  }
}

function onDragOver(i: number, e: DragEvent) {
  if (dragIndex.value < 0 || i === dragIndex.value) return
  e.preventDefault()
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
  const arr = [...(working.value ?? displayed.value)]
  const moved = arr.splice(dragIndex.value, 1)[0]
  if (!moved) return
  arr.splice(i, 0, moved)
  working.value = arr
  dragIndex.value = i
}

function onDrop() {
  dropped.value = true
  if (working.value) {
    order.value = working.value.map((it) => it.key)
    try {
      localStorage.setItem(ORDER_KEY, JSON.stringify(order.value))
    } catch {
      // localStorage 不可用时忽略
    }
  }
  resetDrag()
}

function onDragEnd() {
  if (!dropped.value) {
    // 未投放：松手归位
    working.value = null
  }
  resetDrag()
}

function resetDrag() {
  dragIndex.value = -1
  draggingKey.value = ''
  working.value = null
}

// ── 悬浮式二级导航（折叠态点击唤出） ──
const flyout = reactive({ visible: false, top: 0, left: 0 })
const flyoutItems = ref<SidebarChild[]>([])
const flyoutKey = ref('')
const flyoutEl = ref<HTMLElement | null>(null)
const flyoutTriggerEl = ref<HTMLElement | null>(null)

const flyoutGroup = computed(() => displayed.value.find((x) => x.key === flyoutKey.value))

function toggleFlyout(item: SidebarItem) {
  if (flyout.visible && flyoutKey.value === item.key) {
    closeFlyout()
    return
  }
  openFlyout(item)
}

function openFlyout(item: SidebarItem) {
  const el = titleRefs.value[item.key]
  if (!el) return
  flyoutTriggerEl.value = el
  flyoutKey.value = item.key
  flyoutItems.value = item.children ?? []
  flyout.visible = true
  positionFlyout()
  document.addEventListener('scroll', onWindowScroll, true)
  window.addEventListener('resize', onWindowScroll)
}

function closeFlyout() {
  if (!flyout.visible) return
  flyout.visible = false
  flyoutTriggerEl.value = null
  document.removeEventListener('scroll', onWindowScroll, true)
  window.removeEventListener('resize', onWindowScroll)
}

function positionFlyout() {
  const el = flyoutTriggerEl.value
  if (!el) return
  const r = el.getBoundingClientRect()
  flyout.top = r.top
  flyout.left = r.right + 10
  nextTick(() => {
    const node = flyoutEl.value
    if (!node) return
    const h = node.offsetHeight
    if (flyout.top + h > window.innerHeight - 10) {
      flyout.top = Math.max(8, window.innerHeight - h - 10)
    }
  })
}

function onWindowScroll() {
  positionFlyout()
}

function onDocPointerDown(e: PointerEvent) {
  if (!flyout.visible) return
  const target = e.target as Node
  if (flyoutEl.value && flyoutEl.value.contains(target)) return
  if (flyoutTriggerEl.value && flyoutTriggerEl.value.contains(target)) return
  closeFlyout()
}

onMounted(() => {
  document.addEventListener('pointerdown', onDocPointerDown)
  window.addEventListener('resize', scheduleIndicator)
  syncOpenGroup()
  scheduleIndicator()
  window.setTimeout(scheduleIndicator, 380)
})

onBeforeUnmount(() => {
  cancelAnimationFrame(rafId)
  document.removeEventListener('pointerdown', onDocPointerDown)
  window.removeEventListener('resize', scheduleIndicator)
  closeFlyout()
})
</script>

<template>
  <nav ref="navRef" class="sb-nav" :class="{ 'nav-collapsed': collapsed }">
    <div
      class="sb-indicator"
      :style="{ top: ind.top + 'px', height: ind.height + 'px', opacity: ind.opacity }"
    ></div>

    <div
      v-for="(item, i) in displayed"
      :key="item.key"
      class="sb-item"
      :class="{ 'drag-source': draggingKey === item.key }"
      :draggable="!collapsed"
      @dragstart="onDragStart(i, item, $event)"
      @dragover="onDragOver(i, $event)"
      @drop.prevent="onDrop"
      @dragend="onDragEnd"
    >
      <template v-if="item.children">
        <div
          :ref="(el) => setTitleRef(item.key, el)"
          class="sb-title"
          :class="{ active: isGroupActive(item) }"
          @click="onGroupTitleClick(item)"
        >
          <el-icon class="sb-icon"><component :is="item.icon" /></el-icon>
          <span class="sb-label">{{ item.label }}</span>
          <!-- 待办数量同时显示在一级菜单上：不展开分组也能看到有没有待审批，
               展开后子项（审批中心）上的数字是同一个来源，不会打架。 -->
          <span v-if="groupBadge(item)" class="sb-badge sb-group-badge">{{
            groupBadge(item) > 99 ? '99+' : groupBadge(item)
          }}</span>
          <el-icon class="sb-arrow" :class="{ open: openGroup === item.key }"><ArrowRight /></el-icon>
        </div>

        <div v-if="!collapsed" class="sb-sub" :class="{ open: openGroup === item.key }">
          <div class="sb-sub-inner">
            <div
              v-for="(child, ci) in item.children"
              :key="child.path"
              :ref="(el) => setChildRef(child.path, el)"
              class="sb-child"
              :class="{ active: child.path === activePath }"
              :style="{ '--i': ci }"
              @click="onLeafClick(child.path)"
            >
              <el-icon class="sb-icon"><component :is="child.icon" /></el-icon>
              <span class="sb-label">
                {{ child.label }}
                <span v-if="child.badge" class="sb-badge">{{ child.badge > 99 ? '99+' : child.badge }}</span>
              </span>
            </div>
          </div>
        </div>
      </template>

      <div
        v-else
        :ref="(el) => setTitleRef(item.key, el)"
        class="sb-leaf"
        :class="{ active: item.path === activePath }"
        @click="onLeafClick(item.path)"
      >
        <el-icon class="sb-icon"><component :is="item.icon" /></el-icon>
        <span class="sb-label">{{ item.label }}</span>
      </div>
    </div>

    <Teleport to="body">
      <div
        v-if="flyout.visible"
        ref="flyoutEl"
        class="sb-flyout"
        :style="{ top: flyout.top + 'px', left: flyout.left + 'px' }"
      >
        <div class="sb-flyout-head">
          <el-icon class="sb-flyout-icon"><component :is="flyoutGroup?.icon" /></el-icon>
          <span>{{ flyoutGroup?.label }}</span>
        </div>
        <button
          v-for="child in flyoutItems"
          :key="child.path"
          type="button"
          class="sb-flyout-item"
          :class="{ active: child.path === activePath }"
          @click="onLeafClick(child.path)"
        >
          <el-icon class="sb-icon"><component :is="child.icon" /></el-icon>
          <span>
            {{ child.label }}
            <span v-if="child.badge" class="sb-badge">{{ child.badge > 99 ? '99+' : child.badge }}</span>
          </span>
        </button>
      </div>
    </Teleport>
  </nav>
</template>

<style scoped>
.sb-nav {
  position: relative;
  flex: 1;
  min-height: 0;
  padding: 10px 8px 14px;
  overflow-x: hidden;
  overflow-y: auto;
}

.sb-nav::-webkit-scrollbar {
  width: 4px;
}

.sb-nav::-webkit-scrollbar-thumb {
  background: rgba(148, 163, 184, 0.35);
  border-radius: 4px;
}

/* ── 滑动式选中指示器 ── */
.sb-indicator {
  position: absolute;
  z-index: 0;
  left: 8px;
  right: 8px;
  top: 0;
  height: 0;
  border-radius: 10px;
  background: var(--sb-active-bg);
  border-left: 3px solid var(--sb-active-text);
  box-shadow: 0 1px 6px rgba(37, 99, 235, 0.14);
  pointer-events: none;
  transition:
    top 0.26s cubic-bezier(0.22, 1, 0.36, 1),
    height 0.26s cubic-bezier(0.22, 1, 0.36, 1),
    opacity 0.18s ease,
    left 0.26s ease,
    width 0.26s ease,
    transform 0.26s ease;
  will-change: top, height;
}

.nav-collapsed .sb-indicator {
  left: 50%;
  right: auto;
  width: 44px;
  transform: translateX(-50%);
}

.sb-item {
  margin: 2px 0;
}

.sb-item.drag-source {
  opacity: 0.45;
}

.sb-title,
.sb-leaf {
  position: relative;
  z-index: 1;
  height: 40px;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 0 10px;
  border: 1px solid transparent;
  border-radius: 10px;
  color: var(--sb-text);
  font-size: 13px;
  font-weight: 500;
  cursor: grab;
  user-select: none;
  transition: background 0.16s ease, color 0.16s ease, padding 0.26s ease;
}

.nav-collapsed .sb-title,
.nav-collapsed .sb-leaf {
  padding: 0;
  justify-content: center;
  cursor: pointer;
}

.sb-title:hover,
.sb-leaf:hover {
  background: var(--sb-hover);
  color: var(--sb-opened-text);
}

.sb-title.active,
.sb-leaf.active {
  color: var(--sb-active-text);
  font-weight: 600;
}

.sb-icon {
  flex-shrink: 0;
  color: var(--sb-icon);
  font-size: 16px;
}

.sb-title:hover .sb-icon,
.sb-leaf:hover .sb-icon {
  color: var(--sb-active-text);
}

.sb-label {
  min-width: 0;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: opacity 0.2s ease, width 0.2s ease;
}

.nav-collapsed .sb-label {
  opacity: 0;
  width: 0;
}

.sb-arrow {
  margin-left: auto;
  flex-shrink: 0;
  color: var(--sb-icon);
  font-size: 12px;
  transition: transform 0.24s ease;
}

.sb-arrow.open {
  transform: rotate(90deg);
}

.nav-collapsed .sb-arrow {
  display: none;
}

.sb-badge {
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 9px;
  background: #f56c6c;
  color: #fff;
  font-size: 11px;
  font-weight: 600;
  line-height: 18px;
  text-align: center;
  flex-shrink: 0;
}

/* 分组标题上的角标：展开态时紧贴展开箭头左侧。 */
.sb-group-badge {
  margin-left: 6px;
}

/* 折叠态只剩图标：角标退化成一个小红点，避免把图标挤歪。 */
.nav-collapsed .sb-group-badge {
  position: absolute;
  top: 5px;
  right: 10px;
  width: 8px;
  min-width: 8px;
  height: 8px;
  padding: 0;
  font-size: 0;
  line-height: 8px;
  border-radius: 50%;
}

/* ── 手风琴展开：高度自然让位 + 子项依次进入 ── */
.sb-sub {
  display: grid;
  grid-template-rows: 0fr;
  transition: grid-template-rows 0.28s cubic-bezier(0.22, 1, 0.36, 1);
}

.sb-sub.open {
  grid-template-rows: 1fr;
}

.sb-sub-inner {
  min-height: 0;
  overflow: hidden;
}

.sb-child {
  position: relative;
  z-index: 1;
  height: 36px;
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 1px 0 1px 6px;
  padding: 0 10px;
  border-radius: 9px;
  color: var(--sb-text);
  font-size: 13px;
  cursor: pointer;
  opacity: 0;
  transition: background 0.16s ease, color 0.16s ease;
}

.sb-sub.open .sb-child {
  animation: sb-child-in 0.28s cubic-bezier(0.22, 1, 0.36, 1) both;
  animation-delay: calc(var(--i) * 30ms);
}

.sb-child:hover {
  background: var(--sb-hover);
  color: var(--sb-opened-text);
}

.sb-child.active {
  color: var(--sb-active-text);
  font-weight: 600;
}

.sb-child.active .sb-icon {
  color: var(--sb-active-text);
}

@keyframes sb-child-in {
  from {
    opacity: 0;
    transform: translateX(-8px);
  }
  to {
    opacity: 1;
    transform: none;
  }
}

/* ── 悬浮式二级导航（折叠态） ── */
.sb-flyout {
  position: fixed;
  z-index: 4000;
  min-width: 172px;
  padding: 6px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 10px;
  box-shadow: 0 14px 40px rgba(15, 23, 42, 0.22);
}

.sb-flyout-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px 9px;
  margin-bottom: 4px;
  border-bottom: 1px solid var(--line);
  font-size: 12px;
  font-weight: 600;
  color: var(--ink);
}

.sb-flyout-icon {
  color: var(--brand);
  font-size: 15px;
}

.sb-flyout-item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 8px 10px;
  border: none;
  border-radius: 8px;
  background: transparent;
  color: var(--ink-2);
  font-size: 13px;
  text-align: left;
  cursor: pointer;
}

.sb-flyout-item:hover {
  background: var(--surface-2);
  color: var(--brand);
}

.sb-flyout-item.active {
  color: var(--brand);
  font-weight: 600;
}
</style>
