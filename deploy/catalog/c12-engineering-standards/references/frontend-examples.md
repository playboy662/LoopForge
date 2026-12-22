# 前端代码片段

用于 C12 Vue 3 + TypeScript 页面开发。以下是接入片段，不是可独立运行的 demo 工程。示例名 `Example` 只代表当前业务，不固定业务实体、接口路径、字段长度、错误码或组件版本。

本文件属于代码规范层。先读 [前端代码规范](frontend.md) 与目标项目 `AGENTS.md`；组件布局片段见 [UI 样式与交互](frontend-ui.md)。已有组件或请求层已经实现的能力直接复用，不叠加第二套状态机、通知层或 API 封装。这里不包含 mock、固定成功响应或项目运行入口。

## API 类型与适配边界

新项目按已确认接口定义独立 DTO；下面仅展示类型组织，字段以真实契约为准。

```ts
export interface ExampleQueryDTO {
  keyword: string;
  page: number;
  pageSize: number;
}

export interface ExampleDTO {
  id: string;
  name: string;
}

export interface ExamplePageDTO {
  records: ExampleDTO[];
  total: number;
}
```

`getExamplePageApi(query, signal)` 代表项目 API 层的实际方法，返回经过运行时校验的 `Promise<ExamplePageDTO>`。HTTP 响应先按 unknown 处理，严格核对本接口的 Core 封套、业务状态与字段；类型断言不能代替解析。分页字段不同的接口在 API 层按明确契约适配，不接受多个猜测别名来吞掉协议差异。查询 DTO、分页字段和请求取消参数按实际接口修改。

## 列表：取消、迟到和失败

放在列表组件的 `<script setup lang="ts">` 中；`ref`、`onBeforeUnmount` 来自 Vue，DTO 和 API 方法来自本项目。`showListLoadError` 代表已有消息设施的一次安全错误提示；若请求层已提示，页面不重复弹出。

```ts
const rows = ref<ExampleDTO[]>([]);
const total = ref(0);
const loading = ref(false);
let requestVersion = 0;
let pending: AbortController | undefined;

async function loadPage(query: ExampleQueryDTO): Promise<void> {
  const version = ++requestVersion;
  pending?.abort();
  const controller = new AbortController();
  pending = controller;
  loading.value = true;

  try {
    // 示例 DTO 只有标量；嵌套条件需按实际结构快照。
    const result = await getExamplePageApi({ ...query }, controller.signal);
    if (version !== requestVersion || controller.signal.aborted) {
      return;
    }
    rows.value = result.records;
    total.value = result.total;
  } catch {
    if (version !== requestVersion || controller.signal.aborted) {
      return;
    }
    showListLoadError();
  } finally {
    if (version === requestVersion) {
      loading.value = false;
      pending = undefined;
    }
  }
}

onBeforeUnmount(() => {
  requestVersion += 1;
  pending?.abort();
  pending = undefined;
});
```

模板始终保留查询区与表格，只更新其 loading 和数据；失败保留最后一次成功结果，旧结果不得冒充新条件的成功结果。通过项目已有表格状态或简短状态说明标明尚未刷新，并保留重试入口。成功返回空数组时才进入对应空态。若组件自身拥有分页与数据加载，沿其已有扩展点实现这些行为，不额外维护竞争的数据源。

## 表单：校验、防重复和失败保留输入

编辑组件中，`validateDraft` 将项目表单校验适配为 `Promise<boolean>`，字段校验失败返回 false；`buildSubmitDTO` 只提取允许提交的字段及真实接口需要的并发令牌；`submitExampleApi` 区分新增和修改且只在已确认业务成功时 resolve。`showSaveError` 和 `showValidationError` 使用已有安全错误提示，不直接展示原始异常。

`submitting` 绑定按钮 loading、禁用状态及弹窗关闭守卫，保存完成前不允许重开或切换记录。校验期间使用 `validating` 防重复，校验失败继续展示字段错误。

```ts
const validating = ref(false);
const submitting = ref(false);
const emit = defineEmits<{ (event: 'saved'): void }>();
let disposed = false;

onBeforeUnmount(() => {
  disposed = true;
});

async function submitForm(): Promise<void> {
  if (disposed || validating.value || submitting.value) {
    return;
  }
  validating.value = true;
  let valid = false;
  try {
    valid = await validateDraft();
  } catch {
    if (!disposed) {
      showValidationError();
    }
    return;
  } finally {
    validating.value = false;
  }
  if (!valid || disposed) {
    return;
  }

  submitting.value = true;
  try {
    await submitExampleApi(buildSubmitDTO());
  } catch {
    if (!disposed) {
      showSaveError();
    }
    return;
  } finally {
    submitting.value = false;
  }

  if (!disposed) {
    showSaveSuccess();
    emit('saved');
  }
}
```

父列表在实际组件的 saved 事件中关闭编辑器并刷新：

```ts
async function handleSaved(): Promise<void> {
  closeEditor();
  // loadPage 自行处理刷新失败，不把写入成功改报为保存失败。
  await loadPage(currentQuery());
}
```

校验异步返回前也可能发生关闭、切换记录或组件卸载。页面应在 `validating || submitting` 时通过实际组件守卫阻止这些操作；确需允许关闭时，改用该次编辑会话标识使过期校验、回填和保存响应失效。用户取消不应清除其他编辑会话的草稿，也不保证已发出的服务端写入被撤销。

组件事件、表单校验返回方式、错误提示责任和关闭守卫必须按安装版本接入；不要从片段臆造某个 C12 组件的 props 或事件名称。新增、编辑、详情和删除的完整范围仍以需求及 `frontend.md` 为准。
