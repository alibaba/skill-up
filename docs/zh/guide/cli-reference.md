# CLI 命令参考

skill-up 提供以下命令，覆盖评测的完整生命周期：校验、运行、查看用例、生成报告和格式迁移。

---

## skill-up run

运行评测用例，生成评估报告。

```bash
skill-up run [path] [flags]
```

### 参数

| 参数   | 说明                                                                                                                                              |
| :----: | :-----------------------------------------------------------------------------------------------------------------------------------------------: |
| `path` | `eval.yaml` 的路径，或 skill 目录（解析为 `<目录>/evals/eval.yaml`）。省略时从当前目录逐级向上查找同时包含 `SKILL.md` 和 `evals/eval.yaml` 的目录 |

### Flags

| Flag                  | 默认值                       | 说明                                                                                                                                                     |
| :-------------------: | :--------------------------: | :------------------------------------------------------------------------------------------------------------------------------------------------------: |
| `--auto`              | `false`                      | 自动检测 `evals/` 目录，`eval.yaml` 优先于 `evals.json`；支持直接消费 Anthropic `evals.json`。传入 `evals/evals.json` 或 `evals/eval.yaml` 的路径时运行该文件 |
| `--include-case-name` | —                            | 只运行匹配的用例（支持 glob，可多次指定）                                                                                                                  |
| `--exclude-case-name` | —                            | 排除匹配的用例（支持 glob，可多次指定）                                                                                                                    |
| `--format`            | —                            | 附加报告格式：`junit` / `html`（可多次指定）。`result.json` 始终写入；`--format junit` 生成 `report.xml`，`--format html` 生成 `report.html`；`--format json` 为空操作 |
| `--output-dir`        | 与 skill 目录同级的 `<skill-name>-workspace/` | 报告和产物的输出目录                                                                                                                       |
| `--workspace`         | —                            | 复用已有宿主机目录作为 agent workspace。仅支持 `environment.type: none`、`cases.parallelism: 1` 且 benchmark 关闭。agent 可以修改该目录，但 skill-up 永远不会删除它。 |
| `--iteration`         | `0`（auto）                  | 重复运行已选用例，用于稳定性/flaky 采样。`0` 表示在最新 `iteration-N/` 后自动追加一轮，但不汇总历史结果；正整数 `N` 表示运行 N 次采样，产物写入 `iteration-1/` 到 `iteration-N/`；当 `N > 1` 时，终端摘要只覆盖本次命令执行的采样 |
| `--engine`            | 配置文件中的值                | 覆盖 Engine 名称                                                                                                                                          |
| `--provider`          | 配置文件中的值                | 覆盖 `engine.model.provider`。指定后，完整的 `--model` 值将作为不透明模型 ID 透传。                                                                        |
| `--model`             | 配置文件中的值                | 覆盖模型。`kiro` 和 `opencode` 始终透传完整模型 ID。其他引擎未指定 `--provider` 时兼容历史 `provider/name` 写法：前缀是已配置 provider 时拆分，否则完整透传。`qwen_code` 始终拿到完整值：前缀只用于选择 provider 作用域凭据，adapter 自己把拆开的引用重新拼合，供 `-m`、`OPENAI_MODEL` 和报告里的实际模型共同使用，因为 Qwen Code 按完整 ID 解析模型。被 `ZCODE_MODEL` 等 provider 环境变量整体替换的模型按替换值原样转发。 |
| `--parallelism`       | 配置文件中的值                | 覆盖 `cases.parallelism`，用于临时调整用例并行数，取值范围为 1 到 256                                                                                       |
| `--baseline`          | 配置文件中的值                | 为本次运行覆盖 `benchmark.enabled` 为 `true`                                                                                                                |
| `--api-key`           | —                            | 传入 API Key（优先级高于环境变量）                                                                                                                          |
| `--dry-run`           | `false`                      | 校验配置和已选用例，然后打印用例列表和计划的用例执行次数（用例数 × 配置数 × 迭代数），不启动 agent。一次执行可能包含多轮 agent 对话；重试、agent judge 和用户模拟器产生的模型调用不计入其中 |
| `--no-delete`         | `false`                      | 保留 workspace、容器和临时运行目录以便调试。启用 `agent_home: temporary` 时，保留的主目录可能包含凭据。 |
| `--cleanup-sessions`  | `false`                      | 评测后同时删除 agent 为该 workspace 保存的会话目录。目前 `claude_code` 与 `qodercli` 支持：分别删除 `~/.claude/projects/<workspace-key>/` 与 `~/.qoder/projects/<workspace-key>/`（CN 版为 `~/.qoder-cn/projects/<workspace-key>/`）目录，包含会话记录与 memory。默认关闭，因为它会删除今天在评测后仍会保留的历史；显式的 `--cleanup-sessions=false` 会覆盖 `environment.cleanup_sessions: true`，`--no-delete` 优先级最高。 |
| `-v, --verbose`       | `0`                          | 增加日志详细程度。默认输出 `info`；`-v`/`--verbose`/`--verbose=true` 输出 `debug`；`-vv`/`--verbose=2` 输出 `trace`；`--verbose=false` 关闭附加详细日志        |

> **校验范围。** `run` 校验 eval 级配置，以及经过 `--include-case-name` /
> `--exclude-case-name` 筛选的用例。被排除用例的语义校验错误不会阻止运行，
> 但文件读取或元数据错误仍可能阻止筛选。使用 `skill-up validate` 校验整个套件。

YAML 配置加载会拒绝未知字段，包括嵌套结构中的字段以及通过别名或 `<<` 合并引入的字段，
错误包含字段名和行号。`engine.kwargs`、环境变量和 `context.files` 等自由映射仍允许任意键。
`run` 先读取用例 ID 进行筛选，再严格解码选中的用例；缺少 ID 时使用不含扩展名的文件名。
被排除用例中的未知字段和其他字段类型错误不会阻止运行，但无法读取文件、YAML 语法错误或
无效 ID 仍会在筛选前报错。合并引入的 `judge` 和 `judges` 也参与显式空值和互斥校验。

> **已有 workspace 的状态语义。** `--workspace` 会让所有已选 case、retry 和
> iteration 串行复用同一个目录；配置的 setup、fixture、skill 安装及 agent 修改都会
> 传递到后续执行。报告 `--output-dir` 和 `--event-log` 必须位于该目录之外。若每个
> 结果必须从完全一致的状态开始，请只选择一个 case、执行一轮 iteration，并关闭 retry。

### 示例

```bash
# 运行所有用例
skill-up run ./evals/eval.yaml

# 也可以传入 skill 目录，此时加载 ./my-skill/evals/eval.yaml
skill-up run ./my-skill

# 只运行匹配的用例
skill-up run ./evals/eval.yaml --include-case-name "basic-*"

# 在已经准备好的本地 workspace 中评测 agent
skill-up run ./evals/eval.yaml --workspace /path/to/project --parallelism 1 --no-delete

# 排除特定用例
skill-up run ./evals/eval.yaml --exclude-case-name "*-old" --exclude-case-name "*-deprecated"

# 指定 Engine 和模型
skill-up run ./evals/eval.yaml --engine codex --model openai/gpt-4

# 当前缀不是已配置 provider 时，保留包含斜杠的上游模型 ID
skill-up run ./evals/eval.yaml --engine claude_code --model anthropic_modelscope/deepseek-v4-pro

# 显式指定已配置的 provider 后，无条件保留带斜杠的完整模型 ID
export GATEWAY_API_KEY=your-key
export GATEWAY_BASE_URL=https://gateway.example.com/openai/v1
skill-up run ./evals/eval.yaml --engine codex --provider gateway --model team/model-v2

# 临时覆盖用例并行数
skill-up run ./evals/eval.yaml --parallelism 4

# 启用基线对比
skill-up run ./evals/eval.yaml --baseline

# 生成多种格式报告
skill-up run ./evals/eval.yaml --format json --format html --format junit

# 本次命令连续运行 3 次采样，产物分别写入 iteration-1/ 到 iteration-3/，终端打印简单 flaky 摘要
skill-up run ./evals/eval.yaml --iteration 3

# 自动检测模式（直接消费 Anthropic evals.json）
skill-up run --auto
skill-up run --auto --engine codex
skill-up run ./my-skill/ --auto
```

### 退出码

| 退出码 | 含义                  |
| :----: | :-------------------: |
| `0`    | 所有用例通过           |
| `1`    | 有用例失败或执行出错    |

> CI 集成时可直接根据退出码判断评测是否通过。

### OTLP Trace 上报

默认不启用 telemetry。设置标准 OpenTelemetry 环境变量后，`skill-up run` 会通过 OTLP 上报运行链路，并在 verbose slog 日志中附带 `trace_id` / `span_id`：

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317
export OTEL_EXPORTER_OTLP_PROTOCOL=grpc
export OTEL_METRICS_EXPORTER=otlp
export OTEL_RESOURCE_ATTRIBUTES=deployment.environment=local,service.namespace=skill-up
skill-up run ./evals/eval.yaml -v
```

也可以使用 trace 专用配置覆盖通用配置，例如 `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`、`OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`。目前支持 `grpc` 和 `http/protobuf`。

`OTEL_METRICS_EXPORTER=otlp` 会开启低基数指标上报，包括 run/case/runtime exec 的计数与耗时；也支持 `OTEL_METRICS_EXPORTER=console` 用于本地调试。`OTEL_RESOURCE_ATTRIBUTES` 会作为 resource 属性一起上报。需要显式关闭 metrics 时可设置 `OTEL_METRICS_EXPORTER=none`。

---

## skill-up validate

校验评测配置文件是否合法。建议在运行前先执行校验。

同时读取 eval 和所有 case 声明的 mocked MCP fixture，并使用与 `run` 相同的检查。
文件缺失、YAML 错误或工具定义无效时校验失败，不会启动服务器。
对于用例会安装的每个真实 MCP Server，按 `run` 的传输检查校验 `eval.yaml` 中的取值：
`transport` 无法识别，或 HTTP 缺少 `endpoint`、stdio 缺少 `command` 时校验失败。
不检查 `config_ref` 文件提供的取值，也不检查真实服务器的凭据或连接状态。

```bash
skill-up validate [path to eval.yaml or skill directory]
```

参数与 `run`、`list-cases` 接受相同的两种形式：`eval.yaml` 的路径，或 skill 目录（解析为
`<目录>/evals/eval.yaml`）。省略参数时，从当前目录逐级向上查找同时包含 `SKILL.md` 和
`evals/eval.yaml` 的目录。

### 示例

```bash
skill-up validate
skill-up validate ./evals/eval.yaml

# 也可以传入 skill 目录，此时加载 ./my-skill/evals/eval.yaml
skill-up validate ./my-skill
```

成功输出：

```plain
✓ eval.yaml is valid (loaded 3 case(s))
```

校验会检查：

- `eval.yaml` 和所有引用的 case 文件是否存在且格式正确
- 必填字段是否完整
- 字段值是否合法

### Skill 内容检查（`--skill`）

```bash
skill-up validate --skill <skill 目录路径> [--uncited] [--strict]
```

对单个 skill 的源文件做内容完整性检查。这是源码级检查：它看不到一次
run 在 `skills.include`/`skills.exclude` 过滤后实际安装的内容，也不会在
评测前自动执行。发现的问题逐条输出 warning：

- SKILL.md 以闭合的 YAML frontmatter（`---` 围栏）开头
- frontmatter 中 `name`、`description` 字段非空
- 正文中引用的 `references/`、`assets/`、`scripts/` 相对路径在磁盘上存在。
  正文按 CommonMark 解析：正文行文、本地链接/图片目标、以及引用路径的行内代码
  均参与检查；代码块、远程 URL 和原始 HTML 视为文档示例或外部资源，不参与检查。
  引用路径带不带前导 `./` 均可识别，同一路径的等价写法（`references/./guide.md`，
  或链接目标中的 `references/my%20guide.md`）会先归一化再比对。文件名中的字符
  完整保留：链接目标按 CommonMark 的渲染规则解析（`<references/my guide.md>`、
  `assets/diagram\(1\).png`），本地链接只按链接目标检查，不检查链接文字；行内
  代码按字面读取（`assets/icon@2x.png`；`references/my guide.md` 在该文件存在时
  整体视为文件名），末尾的 `#锚点` 不计入文件名；正文行文中的路径也可以包含中文等
  非 ASCII 文字（`references/指南.md`）。正文行文中遇到空格即视为路径结束，文件名
  含空格时请用链接目标或行内代码引用。不能对应到已存在文件的行内代码按命令行处理，
  只检查第一个词，即脚本本身（`scripts/build.sh --output assets/out.png` 只检查
  `scripts/build.sh`）。命令参数和同一段行内代码里的后续命令都不算引用，因为它们
  常常是命令要生成的文件；命令要读取的附件，请单独用行内代码或链接引用

传入 `--uncited` 时，还会报出这些目录下存在、但从正文出发不可达的文件。
SKILL.md 尾部被截断时，丢失段落引用过的附件会悄无声息地变成孤立文件，这项
报告可以把它们找出来。可达性是传递的：被引用的 markdown 文档链接到的文件、
被引用的脚本以根相对路径或 `./` 相对路径提到的文件，都视为已被引用，即使
SKILL.md 从未直接点名。点文件（`.DS_Store`、`.gitkeep`、点目录）属于本地
元数据，不参与检查；以链接目标形式引用目录（如 `[docs](references/)`）即视为
覆盖其下所有文件。这项报告需要显式开启，因为可达性是启发式的：脚本通过计算
得到的路径加载的文件（`$(dirname "$0")/lib.sh`、Python import），以及 SKILL.md
只作为命令参数提到的文件，即使 skill 能正常工作也会被报出。

通过 `--skill` 传入的目录若没有 SKILL.md，本身即为一条告警。
传入 `--strict` 可将 warning 提升为失败（退出码 1），同时传入 `--uncited` 时
也包括未引用附件；不传则仅打印 warning、退出码为 0。`--skill` 不能与
位置参数同时使用，`--uncited` 和 `--strict` 只对 `--skill` 生效。

成功输出：

```plain
✓ skill content check passed (./skills/my-skill)
```

---

## skill-up list-cases

列出评测配置中的所有用例，方便快速查看。

此命令严格解码所有引用的用例；未知 YAML 字段和字段类型错误会导致加载失败。
它不执行语义校验，也不运行 judge。检查配置语义请使用 `validate`。

```bash
skill-up list-cases [path to eval.yaml or skill directory]
```

参数与 `run`、`validate` 接受相同的两种形式：`eval.yaml` 的路径，或 skill 目录（解析为
`<目录>/evals/eval.yaml`）。省略参数时，从当前目录逐级向上查找同时包含 `SKILL.md` 和
`evals/eval.yaml` 的目录。

### 示例

```bash
skill-up list-cases
skill-up list-cases ./evals/eval.yaml

# 也可以传入 skill 目录，此时加载 ./my-skill/evals/eval.yaml
skill-up list-cases ./my-skill
```

输出示例：

```plain
ID                    Title                           Tag              Prompt
basic-success         Agent should find null bug      functional_test  Review the current diff and report ...
edge-case-empty       Handle empty input gracefully   functional_test  Review an empty repository with no ...
regression-001        Fix: no longer misreports       functional_test  Review the payment processor code ...
```

---

## skill-up report

从已有的评测结果文件重新生成报告，无需重新运行评测。

```bash
skill-up report <path to result.json> [flags]
```

### Flags

| Flag           | 默认值                  | 说明                                                |
| :------------: | :---------------------: | :-------------------------------------------------: |
| `--format`     | `json`                  | 报告格式：`json` / `junit` / `html` / `markdown`（可多次指定） |
| `--output-dir` | `result.json` 所在目录   | 报告输出目录（不存在时自动创建）                     |

### 示例

```bash
# 从结果生成 HTML 报告
skill-up report result.json --format html

# 同时生成多种格式
skill-up report result.json --format json --format junit --format html --format markdown

# 生成用于 CI 或 PR 评论的 Markdown 摘要
skill-up report result.json --format markdown

# 指定输出目录
skill-up report result.json --format html --output-dir ./reports
```

### 报告格式说明

| 格式    | 文件          | 用途                                                                |
| :-----: | :-----------: | :-----------------------------------------------------------------: |
| `json`  | `report.json` | 机器可读的结构化数据，可被其他工具消费                                |
| `junit` | `report.xml`  | JUnit XML 格式，可被 CI 系统（Jenkins、GitHub Actions 等）解析        |
| `html`  | `report.html` | 人类可读的可视化报告，用浏览器打开查看                                |
| `markdown` | `report.md` | 简洁的 Markdown 摘要，适用于 CI 日志和 GitHub PR 评论                |

对于单次运行的报告，`markdown` 仅可用于 `skill-up report`，即对已有的 `result.json` 做离线格式转换。`skill-up run --format`、`skill-up debug report --format`、`skill-up debug judge --report` 以及 `eval.yaml` 的 `report.formats` 目前均不接受该格式。

---

## skill-up compare

离线比较两次或多次运行的 `result.json` 或同结构的 `report.json`，无需调用 Agent 或 Judge。
第一个文件是基准。后续文件按输入顺序分别与基准比较。例如，输入 A、B、C 时，会比较 A 与 B、A 与 C。

```bash
skill-up compare <result.json> <result.json>... [flags]
```

### Flags

| Flag | 默认值 | 说明 |
|---|---|---|
| `--format` | `text` | 输出格式，可选 `text`、`json`、`html` 或 `markdown` |
| `--output` | 标准输出 | 写入指定文件，父目录须已存在，不能覆盖输入文件 |
| `--baseline-label` | 第一个文件的路径 | 自定义基准名称 |
| `--candidate-label` | 各候选文件的路径 | 若使用此参数，须按输入顺序为每个候选文件各指定一次 |
| `--fail-on-regression` | `false` | 任一共有用例从 PASS 变为其他状态时，返回非零退出码 |
| `--max-token-increase-percent` | 不限制 | 运行总 token 数相对基准的最大增幅，单位为百分比，须为有限非负数 |

### 示例

```bash
# 将两个候选版本分别与基准比较，生成一份 HTML 报告
skill-up compare baseline/result.json a/result.json b/result.json \
  --candidate-label A --candidate-label B --format html --output comparison.html

# 在 CI 中检查用例回退和 token 增幅
skill-up compare old/result.json new/result.json --format markdown \
  --output comparison.md --fail-on-regression --max-token-increase-percent 20
```

比较时按用例 ID 对齐。每个用例优先选取 `with_skill` 结果，其次选取其他非基准配置，
最后才选取 `without_skill`。新增和移除的用例单独列出，不计入回退。
用例 ID 相同不代表提示词或评分规则相同，比较前请核对这些条件。

token 增幅按每次运行中所有配置的总量（`total_tokens`）计算。启用增幅限制后，如果任一方缺少总量，
或基准为零而候选值大于零，检查就会失败。任一候选未通过检查时，命令会先输出报告，再返回非零退出码。
在 HTML 中切换比较对象不会改变命令行检查使用的基准。

---

## skill-up init

写出一份 skill-up 用户配置文件。完整的加载顺序与字段说明见 [用户配置](./user-config)。

```bash
skill-up init [flags]
```

### Flags

| Flag       | 默认值       | 说明                                                                                            |
| :--------: | :----------: | :---------------------------------------------------------------------------------------------: |
| `--local`  | `false`      | 写到 `$PWD/.skill-up.yaml` 而不是 XDG 路径                                                       |
| `--config` | —            | **读取源**文件（先校验，再原样拷贝，注释保留）。未提供时写出带注释的模板                          |
| `--print`  | `false`      | 输出到 stdout，而不是写盘                                                                        |
| `--force`  | `false`      | 覆盖已存在的目标文件                                                                             |

> `--config` 只能指定一次。对 `init`，它仅指定拷贝来源；对其他子命令，它选择可信任变量展开的显式配置层。见[凭据信任边界](./user-config.md#凭据信任边界)。相对路径的 `XDG_CONFIG_HOME` 不影响默认写入位置。

### 示例

```bash
# 写出带注释的模板
skill-up init                                  # -> ~/.config/skill-up/config.yaml
skill-up init --local                          # -> ./.skill-up.yaml
skill-up init --print                          # -> stdout

# 从已有配置初始化（先校验，注释完整保留）
skill-up init --config ./team-config.yaml          # -> ~/.config/skill-up/config.yaml
skill-up init --config ./team-config.yaml --local  # -> ./.skill-up.yaml
skill-up init --config ./team-config.yaml --print  # 校验后输出到 stdout

# 覆盖
skill-up init --local --force
```

---

## skill-up import

将 Anthropic `evals.json` 格式的用例一次性转换为 skill-up 的原生 YAML 格式。

```bash
skill-up import <path to evals.json> [flags]
```

### Flags

| Flag       | 默认值                  | 说明      |
| :--------: | :---------------------: | :-------: |
| `--output` | evals.json 同级目录     | 输出目录   |

### 示例

```bash
# 转换 Anthropic 格式到当前目录
skill-up import ./evals/evals.json

# 指定输出目录
skill-up import ./evals/evals.json --output ./new-evals
```

转换后会生成：

- `eval.yaml` — 评测入口配置（带默认值，需根据实际情况调整）
- `cases/*.yaml` — 每个 eval 条目转换为一个用例文件

> `import` 和 `--auto` 的区别：`import` 是一次性格式转换，之后在 YAML 文件上维护；`run --auto` 是运行时直接消费 `evals.json`，不生成中间文件。详见 [从 Anthropic 格式迁移](./migration)。

---

## 产物目录结构

评测运行后会在输出目录生成以下结构：

```plain
<skill-name>-workspace/
  stability.json                  # 仅在 --iteration N 且 N > 1 时生成
  iteration-1/                    # 第一轮迭代
    benchmark.json                # 汇总统计
    <case-id>/
      with_skill/                 # Skill 安装后的执行结果
        outputs/                  # Agent 生成的文件
          workspace/              # collect_artifacts 命中的文件（保留相对路径）
        grading.json              # 评估结果
      without_skill/              # 基线对比结果（仅 benchmark.enabled=true 时）
        outputs/
          workspace/
        grading.json
```

`outputs/workspace/` 子目录仅在配置了 `collect_artifacts` 时出现，详见[编写评测 → 采集 workspace 产物](writing-evals.md#采集-workspace-产物collect_artifacts)。

使用 `--iteration N`（`N > 1`）时，`skill-up run` 会在输出目录的根目录生成
`stability.json`，与 `iteration-N/` 目录同级。文件按用例记录通过次数（`passes`）、
采样次数（`trials`）和各状态的次数（`status_counts`）。统计范围仅限本次命令的采样，
不包含 `without_skill` 基线结果。`skill-up compare` 目前不读取此文件。

如需保留这份摘要，请在复用输出目录前将它复制到其他位置。即使下一次只运行一轮，
也会删除原有的 `stability.json`。

### result.json 中的配置标识

每轮迭代的 `result.json` 会保留兼容字段 `engine_name`，并保持
`model_name` 记录请求值的历史语义，
并新增不包含凭据的对象：

- `requested_configuration`：按 YAML、CLI 和凭据优先级解析后的 engine、
  provider 命名空间、model 与 version；
- `applied_configuration`：skill-up 实际传给 CLI 的适配器协议与 model。
  若 applied model 为空，表示模型选择委托给 CLI 的本地或默认设置；若
  adapter 没有主动选择 provider，applied provider 也为空；
- `observed_configuration`：仅当每个 runner session 都明确回报同一个
  model 时存在。缺失表示运行时 model 未知；单个用例明确回报的值会保留在
  `observed_model` 中。

applied configuration 不能证明 CLI 最终采用了该配置，本地设置仍可能覆盖
命令行参数或环境变量。skill-up 不会为了检查本地登录态额外发起模型请求。
当 Codex 的自定义 provider 无法应用时，该 provider 对应的 endpoint 和
credential 也不会注入回退到本地/默认 provider 的调用。

适配器能力警告以及 requested/applied 值也会写入每个 Agent 的
`SessionResult`；其中历史 `model` 字段仅表示 Agent 明确回报的观测值。
API key 等凭据值
不会进入这些字段。

### grading.json 格式

每个用例的评估结果（Anthropic 兼容格式）：

```json
{
  "expectations": [
    {
      "text": "输出包含 null 关键词",
      "passed": true,
      "evidence": "final_message 中包含 'null pointer at line 42'"
    }
  ],
  "summary": {
    "passed": 1,
    "failed": 0,
    "total": 1,
    "pass_rate": 1.0
  }
}
```

> **注意**：工作区目录下的 `grading.json` 采用 Anthropic 兼容格式，仅包含 `expectations` 和 `summary` 两个顶层字段。完整的评估状态（`status`、`turns_executed`、`turns_total`、`assertion_results`）保存在 `result.json` 的 `case_results[].grading` 中。

`result.json` 中的 `grading` 对象包含完整的评估状态：

- **PASS** — 所有断言通过
- **FAIL** — 至少一条断言失败
- **ERROR** — 执行异常（超时、引擎崩溃等）

### benchmark.json 格式

汇总所有用例的统计数据：

```json
{
  "run_summary": {
    "with_skill": {
      "pass_rate": { "mean": 0.83 },
      "time_seconds": { "mean": 45.0 },
      "tokens": { "mean": 3800 }
    },
    "without_skill": null,
    "delta": null
  }
}
```

该文件还在 `runs` 中列出每次运行。运行以 ERROR 结束时（例如 Agent 崩溃或 judge 执行出错），`runs[].result.errors` 为 1，否则为 0。
`benchmark.md` 的逐用例结果会将这些运行标为 ERROR。只有在运行记录了至少一个断言时，才会显示该次运行的断言通过率。
