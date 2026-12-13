# 小红豆 · AI 生图接入示例

在线教程： https://xiaohondou.com/tutorial/image-api/guide.html

在本站 API 密钥页面创建密钥，选择支持图片模型的生图分组。请求无需另外传分组名称或编号；当前模型与价格以本站配置为准。

## 1. 安装与配置

需要 Python 3.10 或更高版本。在解压目录中安装依赖：

~~~sh
python -m pip install -r requirements.txt
~~~

Mac / Linux（没有 python 命令时使用 python3）：

~~~sh
export XIAOHONDOU_API_KEY='你的API密钥'
~~~

Windows PowerShell：

~~~powershell
$env:XIAOHONDOU_API_KEY='你的API密钥'
~~~

默认 Base URL 为 https://zl.xiaohondou.com/v1 。也可把 XIAOHONDOU_BASE_URL 环境变量设置为 https://xiaohondou.com/v1 。密钥保存在后端环境变量中，不要放入公开网页。

## 2. 查看当前密钥的模型目录

~~~sh
python client.py --models
~~~

使用 GET /v1/models，不使用 /v1/images/models。目录列出当前密钥可见模型；可见不代表所有尺寸、返回格式均已验证。

## 3. 文字生成图片

~~~sh
python client.py --model gpt-image-2.5-sunburst --prompt "一只蓝色陶瓷杯，木桌，自然光，商品摄影，横向构图" --size 2048x1152 --output-dir output
~~~

调用 POST /v1/images/generations，每次请求一张，使用 b64_json、stream=false。

## 4. 参考图编辑

把 reference.png 放在当前目录，或传入实际图片路径：

~~~sh
python client.py --model gpt-image-2.5-sunburst --prompt "保留参考图产品外形，把背景改为浅灰色摄影棚" --size 2048x1152 --image reference.png --output-dir output
~~~

调用 POST /v1/images/edits，使用 multipart/form-data，文件字段为 image。客户端要求每张图片非空且小于 20 MiB；可重复使用 --image，模型是否支持多张参考图需单独确认。

## 5. 尺寸与保存结果

size 是像素宽x高，使用英文小写 x，例如 1024x1024、2048x1152、1152x2048。4K 示例为 3840x2160 / 2160x3840，是否支持取决于模型；不保证请求尺寸等于成品尺寸。

生成结果保存在 output 下的独立子目录。metadata.json 记录状态、真实像素、文件 SHA256 与请求编号。Base64 和 data URI 自动解码保存；普通 HTTPS 图片地址只保存供自行下载，不自动下载。

先检查 HTTP 状态和 JSON error，再核对实际图片。到 https://xiaohondou.com/usage 核对时间、模型、费用。POST 不自动重试；超时不代表未生成或未扣费，先核对记录再决定是否重发。

客户端连接超时 15 秒、读取空闲超时 600 秒；读取空闲超时不是整个任务的总时限。费用和配额按当前密钥所属分组配置结算。

## 6. 使用范围

模型名、4K、多图、URL 返回和流式支持以实际服务与所选模型为准。本接入示例不构成所有组合均已实测的承诺。需要帮助时联系 https://xiaohondou.com/support ，提供时间、模型、报错文字及请求编号，不要发送完整密钥。
