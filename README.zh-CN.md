# QuotaPulse

[![ci](https://github.com/itswl/quotapulse/actions/workflows/ci.yml/badge.svg)](https://github.com/itswl/quotapulse/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/itswl/quotapulse)](https://github.com/itswl/quotapulse/releases)

**在你依赖的东西用完或到期之前告诉你。**

一个自托管的小服务，盯两类东西：

- **会用完的** —— 预付的 API 余额、会重置的套餐配额、某个工具这个月花了多少 ——
  并算出*每一样还能撑多久*；
- **会到期的** —— 续费、到期日、生日，公历农历都行。

情况有变化时它才说话：余额照这个速度要见底了、情况变糟了、恢复了、日子快到了。
而不是每天早上重复一遍。一个二进制、一个 SQLite 文件、一个看板——还有在你旁边干活
的智能体：看板里你能做的，智能体都能通过 MCP 做，自己做或者先问你，做了什么、
为什么做，都会记下来。

[English](README.md)

![总览：需要关注什么、每个额度还能用多久、接下来有什么日子](docs/images/overview-zh-light.png)

## 它做什么

**预测，而不是跟阈值比大小。** "还剩 430"说明不了什么；"照这个速度 22 号用完"才是
可以行动的信息。日均消耗的算法里近期权重更高，所以一次性的批量任务会逐渐淡出，
新的使用习惯几天内就能反映出来。阈值仍然保留，作为最后一道防线。

**分得清配额和余额。** 编程套餐的 5 小时窗口和每月的工具额度是两个独立的额度，
各有自己的重置时间；知道窗口多长，就能判断它撑不撑得到重置。

**能发现泄露，又不乱报。** 一阵突增的消耗只有同时满足两点才算事件：确实比平时
快了好几倍，*并且*照这个速度几天内余额就没了。安静了一周后花掉 2.5 块，对一个
500 块的余额来说不是新闻。

**有变化才通知。** 事件会开启、可能升级、最后恢复，通知就发生在这几个节点上。
警告只说一次；只有没人确认的*严重*事件才会每天提醒。免打扰时段里能等的都顺延，
夜里自己恢复了的问题不会再通知你。

**日期，农历也算对。** 每周、每月、每年、每隔 N 个周期、一次性。农历生日每年都
落在正确的那天，包括当月少一天的年份（腊月三十在只有二十九天的年份落在除夕）。

| | |
| --- | --- |
| ![一项额度：它的历史、走势，以及盯着它的规则](docs/images/meter-zh-light.png) | ![日期：每一个这次落在哪一天](docs/images/dates-zh-light.png) |

**在你看得到的地方通知你。** 飞书、钉钉、企业微信、Slack、Telegram、ntfy、Bark、
普通 Webhook，或者浏览器本身。每个渠道可以选主题、选严重级别。投递走发件箱并自动
重试；一个渠道连续失败，会通过其他渠道告诉你。

**智能体在你旁边干活。** 它能在长任务开跑前查余量、帮你记着续费日，还能自己接手
日常的问题：先行处理，能解决的解决掉并说明做了什么，剩下的附上留言转交给你——只有
这时才会吵醒你。每个智能体能做什么由你决定：可以直接做、先问你、或者不行。它请你
批准的变更会出现在「此刻」页上，事先演练过，逐项列出会改什么；谁做了什么、为什么，
都在记录里。详见 [docs/agents-and-the-person.md](docs/agents-and-the-person.md)。

**什么都可以上报。** 平台没有接口？把数字推过来就行：`POST /api/v1/ingest`。
上报的额度享有同样的预测和规则。

## 先试试

不需要任何密钥 —— 演示模式用真正的引擎对着一个假的互联网跑：

```bash
docker run --rm -p 8080:8080 ghcr.io/itswl/quotapulse demo --lang zh
# 打开 http://localhost:8080，密码：demo
```

演示密码是公开的，这个实例只用来逛逛、什么都不存：请在本机试，不要让它在
本机之外可达。

## 部署

一个文件，什么都不用设：

```bash
curl -fsSLO https://raw.githubusercontent.com/itswl/quotapulse/main/docker-compose.yml
docker compose up -d
```

打开 http://localhost:8080，选一个密码；语言和时区已经按你的设备填好了。
然后添加一个账户、一个通知渠道、一个日期。所有配置都在看板里完成。compose 文件
默认只把端口发到本机；要从局域网访问，在 `.env` 里写 `QUOTAPULSE_PORT=8080`
（设置完密码之后，并放在 TLS 反代后面）。

- **一小时内完成设置。** 新装的实例启动后一小时内，谁先打开谁来设置。超过一小时，
  或者里面已经有东西了，就要用日志里的一次性链接：`docker compose logs quotapulse`。
- **忘了密码？** 运行
  `docker compose exec quotapulse /quotapulse reset-password`，它会给出一个重新选
  密码的链接。
- **升级。** 镜像发布在 `ghcr.io/itswl/quotapulse`，支持 amd64 和 arm64。compose 文件
  跟着 2.x 走：`docker compose pull && docker compose up -d` 会拉到最新的 2.x。想停在
  某个版本，就在旁边的 `.env` 里写上 `QUOTAPULSE_VERSION=2.0.7`。从 1.x 升级，先看
  [docs/upgrading-to-2.md](docs/upgrading-to-2.md)。
- **数据目录**是 `quotapulse-data` 卷，也就是容器里的 `/data`。容器只为了接管它才以
  root 启动，随后就以目录主人的身份运行——新卷交给镜像自己的用户 65532。在 `.env`
  里设 `QUOTAPULSE_USER=$(id -u):$(id -g)`，就以你自己的身份运行。
- **从源码构建：**
  `docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build`。
  不用 Docker：`npm --prefix web ci && npm --prefix web run build`，然后
  `go build ./cmd/quotapulse`，再 `./quotapulse`。
- **对外暴露之前先在前面加一层 TLS**，任何反向代理都行。看板的实时更新是一个
  长连接响应，不要给它开缓冲。

### 把已有的安装迁进卷里

之前的 compose 文件把数据放在 `./data`，换成新文件后 `quotapulse-data` 卷是空的。
第一次启动前先把目录拷进去：

```bash
docker compose stop quotapulse && docker volume create quotapulse-data
docker run --rm -v quotapulse-data:/data -v "$PWD/data:/src:ro" alpine \
  sh -c 'cp -a /src/. /data/ && chown $(stat -c %u:%g /src) /data && chmod 700 /data'
```

### 环境变量

全都可以不设：关注什么、通知发到哪里、怎样提醒，都存在数据库里，在看板上改。

| 变量 | 默认值 | |
| --- | --- | --- |
| `QUOTAPULSE_PASSWORD` | 在看板里选 | 在这里设登录密码；这样看板里就改不了它 |
| `QUOTAPULSE_DATA` | `./data`（镜像里是 `/data`，即 `quotapulse-data` 卷） | 数据库、每日备份和密钥文件都在这里 |
| `QUOTAPULSE_LISTEN` | `:8080` | |
| `QUOTAPULSE_SECRET` | 数据目录里的密钥文件 | 用来加密保存的凭据。设一次，之后不要改 |
| `QUOTAPULSE_BOOTSTRAP` | — | 数据库为空时导入的[配置包](docs/bundle.md) |
| `QUOTAPULSE_MUTE` | — | 设为 `1` 时通知只记录、不发送 |
| `QUOTAPULSE_ALLOW_PRIVATE` | — | 设为 `1` 时平台读取与通知可访问私网/回环地址；默认只访问公网地址 |
| `QUOTAPULSE_TRUST_PROXY` | — | 设为 `1` 时信任 `X-Forwarded-For`/`-Proto`；仅在自己控制的反代后面使用 |
| `QUOTAPULSE_LOG`、`QUOTAPULSE_LOG_LEVEL` | `text`、`info` | `json` 输出结构化日志 |
| `TZ`、`QUOTAPULSE_LANG` | 设置时询问 | **全新安装**的时区和语言（`en`、`zh`），设了就不再询问；之后在看板里改 |

## 支持的平台

内置：DeepSeek、智谱 GLM Coding Plan、OpenRouter、硅基流动、月之暗面 Kimi、
火山引擎、阿里云、TikHub、UniAPI。

一个平台就是一个 HTTP 请求加一段 jq 表达式，所以接入你自己的平台只要几行、不用
写代码 —— 在看板里完成，还能用你自己的 Key 当场测试。详见
[docs/providers.md](docs/providers.md)，那里也写明了每个内置定义是怎么验证的。

## 给智能体用

在 **设置 → 智能体** 里添加一个智能体，并决定它能做什么：`read` 用来查询，`act` 处理
问题和日期，`ingest` 上报读数，`admin` 其余一切——每一项都可以选「可以」「先问我」或
「不行」。密钥只显示一次，同时给出可以直接贴进 MCP 客户端的配置：

```json
{"mcpServers": {"quotapulse": {"type": "http", "url": "https://pulse.example/mcp",
  "headers": {"Authorization": "Bearer qp_…"}}}}
```

| | |
| --- | --- |
| `whoami`、`inbox` | 它能做什么、是否先行处理；哪些事归它处理 |
| `attention`、`list_meters` | 现在有什么问题、接下来有什么；每个额度一个词的余量判断 `headroom`：`ok`、`low`、`exhausted`、`unknown` |
| `get_incident`、`acknowledge`、`note_incident`、`hand_over` | 处理一个问题：看经过、说明做了什么、附上留言转交给你 |
| `changes` | 自它上次查看以来发生了什么——长轮询，有新情况才醒 |
| `add_date`、`update_meter`、… | 每次变更都要写 `reason` 进记录，大多数还能用 `dry_run` 先演练 |

这只是[六十来个操作](docs/operations.md)中的几个——看板能做的一切。同样的操作也能
通过 HTTP 调用：`POST /api/v1/ops/{name}`；在命令行里：`quotapulse call whoami`。

让一个智能体**先行处理**，新问题就会先交给它：你的渠道会等几分钟，它处理掉了，就
不会吵醒你。严重的问题无论如何都第一时间送到你手上。完整的模型见
[docs/agents-and-the-person.md](docs/agents-and-the-person.md)。

工具只说明自己返回什么。怎么用好 QuotaPulse——如实解读剩余天数、跑大任务前先查
账户余量、把「妈妈的农历生日」转成正确的规则、处理并转交问题——写在一个 skill 里：
[`.agents/skills/quotapulse`](.agents/skills/quotapulse/SKILL.md)。支持 **Skills
扩展** 的 MCP 客户端连接 `/mcp` 就能拿到它（名为 `quotapulse` 的 skill），什么都不用
装；其他客户端也能把这些文件当作资源读取，地址在 `skill://quotapulse/` 下。想在别处
使用，用 `npx skills add itswl/quotapulse` 安装，或者把这个目录复制到你的智能体的
skills 目录里。

## 用脚本上报

```bash
curl -X POST https://pulse.example/api/v1/ingest \
  -H "Authorization: Bearer qp_…" -H "Content-Type: application/json" \
  -d '{"meter": "claude-code", "kind": "counter", "unit": "USD", "value": 61.75}'
```

[`scripts/claude-code-usage.py`](scripts/claude-code-usage.py) 会上报 Claude Code
本月的花费，挂在 cron 里跑就行。给这个额度设一个月度预算，本月有超支趋势时会提醒
你；再设一个"多久没上报就提醒"，脚本停了你也会知道。

## 备份

数据库每天备份一次到 `/data/backups/`，保留最近七份。想要一份看得懂的副本，或者
搬到另一台机器：

```bash
docker compose exec quotapulse /quotapulse export --secrets > backup.json
```

所有东西都在 `quotapulse-data` 卷里。备份时整个卷一起备 —— 包括密钥文件，否则保存
的凭据解不开 —— 并且先停掉服务，保证副本一致：

```bash
docker compose stop quotapulse
docker run --rm -v quotapulse-data:/data:ro -v "$PWD":/backup alpine \
  tar czf /backup/quotapulse-data.tgz -C /data .
docker compose start quotapulse
```

万一密钥文件丢了，服务器会拒绝启动，而不是在已有凭据的数据库上新建一把
密钥 —— 那样之后保存的东西用哪把密钥都读不出来。`quotapulse export` 仍可运行：它用
一把不落盘的临时密钥，把不依赖凭据就能读到的都导出来。

## 更多

- [docs/agents-and-the-person.md](docs/agents-and-the-person.md) —— 在你旁边干活的智能体：权限、记录、问题归属、先行处理、先问再做
- [docs/operations.md](docs/operations.md) —— 全部操作，给智能体和脚本看
- [docs/API.md](docs/API.md) —— HTTP 接口、Webhook 负载、Prometheus 指标
- [docs/providers.md](docs/providers.md) —— 如何接入一个平台
- [docs/bundle.md](docs/bundle.md) —— 导出、导入，以及从文件启动
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) —— 它是怎么设计的，为什么这样设计
- [docs/upgrading-to-2.md](docs/upgrading-to-2.md) —— 从 1.x 升级
- [docs/migrating-from-0.x.md](docs/migrating-from-0.x.md) —— 从 0.x 迁移

## 开发

```bash
npm --prefix web ci && npm --prefix web run build
go test -race ./...
(cd tools/legacy-import && go test -mod=mod ./...)
npm --prefix web run typecheck && npm --prefix web test

go run ./cmd/quotapulse demo --lang zh                        # 试一下改动
QUOTAPULSE_WEB_DIR=web/dist go run ./cmd/quotapulse demo      # 配合 `npm --prefix web run watch`
```
