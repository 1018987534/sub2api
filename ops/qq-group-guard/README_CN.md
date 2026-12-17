# QQ 群广告识别与禁言

这是 NotRainMeow 的独立 OneBot V11 消费者。每个实例只配置一个群；群主、管理员及登录账号始终豁免。消息、OCR 和图像推理在服务器本地处理。

识别流程：接收新的群消息，检查群与角色，提取文字、图片 OCR 和二维码内容，使用 Qwen3-VL 判定是否为主动推销或导流，再核对真实可见证据。单独出现价格、网址、二维码或商品名不能触发禁言；引用举报、询价或不确定结果进入待复核。暂不自动处理视频或语音，无法读全的图片按证据完整性处理。

首次确认违规禁言3600秒。第二次记录为长期禁言，先设置30天，在到期前24小时内续期。违规次数和续期计划保存到SQLite，重启不清零。管理员手动提前解禁或成员升为管理员后，停止长期续期；保留历史违规次数。

每次处罚前重新读取当前群角色，处罚后读取禁言结束时间。API超时先回读，不重放处罚；未确认结果保留待复核。同一消息重复投递、处罚前排队的连续消息不累计为第二次违规。启用前历史消息不处罚。

运行需要Python3.12及requirements.txt。构建Docker镜像后，将私有config.json和onebot-token以只读方式挂载到/run/guard，将状态目录挂载到/data。服务与NotRainMeow共享容器网络命名空间，连接现有回环HTTP3000及本地模型11434；不发布额外公网端口。现有HTTP节点只需启用enableSse。

私有配置按config.example.json生成，填写实际群号、QQ号及站点域名。mode=enforce启用处罚；mode=observe只识别。凭据只写保护文件和密码库，不提交Git。首次及再次禁言时长为当前固定策略，修改策略需同步core.py与测试。

本地验证：在本目录运行 python3 -m unittest -v test_guard.py。容器内使用相同命令验证提交快照。真实OCR、视觉模型和延迟另由合成样本验证；单元测试不代表模型在所有广告上的准确率。

查看健康状态：docker exec qq-group-guard python service.py --status。停止自动处理：systemctl stop qq-group-guard.service。停止服务不自动解除已生效禁言；可由群管理员在QQ正常解禁。人工解禁事件会取消对应长期续期。

没有算法能保证全部广告都识别且零误判。自动禁言只处理语义结论与可见证据同时成立的消息。现场验收需区分：算法样本、实时消息连接、真实违规触发和禁言读回，不能用健康检查代替处罚验收。

参考项目：

模型使用明确的qwen3-vl:2b-instruct标签。通用2b标签可能指向Thinking版本，固定输出长度下会只生成思考而没有JSON；部署时需核对实际模型标签并运行合成样本。
- https://github.com/RapidAI/RapidOCR ：本地OCR，使用其rapidocr-onnxruntime发行包。
- https://github.com/QwenLM/Qwen3-VL ：本地文字与图像语义判断。
- https://github.com/ollama/ollama ：本地模型服务与结构化输出。
- https://github.com/binglang001/nonebot-plugin-mute-cat ：长期禁言续期的现有实践。此服务未引入其自然语言执行器。
