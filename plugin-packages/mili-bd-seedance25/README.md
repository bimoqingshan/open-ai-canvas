# 米粒 Seedance2.5

米粒 Seedance2.5 视频生成协议插件，支持文字和多模态参考素材，以及异步轮询和 MP4 下载。渠道可配置 480p、720p、1080p、4K 等分辨率档位，插件原样发送所选值，实际可用档位由米粒决定。

- Provider：`mili-bd-seedance25`
- 创建：`POST https://api.miliapi.com/v1/videos`
- 查询：`GET https://api.miliapi.com/v1/videos/{id}`
- 下载：`GET https://api.miliapi.com/v1/videos/{id}/content?download=1`
- 鉴权：米粒 API Key（Bearer）

插件使用宿主的任务持久化、幂等重试、轮询和媒体保存能力。完整字段、素材限制和已知运行时边界见 [`docs/interface.md`](docs/interface.md)。
