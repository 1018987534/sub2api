# 鹈鹕纯程序判定器（试验版）

本目录提供可独立运行的判定方法，**尚未接入生产监控或账号保护**。
不调用模型、视觉模型、嵌入模型或外部判图接口，不产生额外模型评审费用。
生成合同为 gpt-6.3-astra / high；这里只判定已有 SVG，不生成图片，不修改线上配置。

## 运行

需要 Node.js 22+，已有独立托管浏览器的运行目录和 browser-core.mjs。
先查看该实例的 status，复用独立 profile，不能连接用户 Chrome。
从运行目录读取 Playwright、pngjs 的已有依赖，不复制登录态。

    node ops/pelican-check/grade.mjs \
      --input /absolute/path/candidate.svg \
      --reference ops/pelican-check/fixtures/accepted.svg \
      --browser-root "$BROWSER_ROOT" \
      --browser-module "$BROWSER_MODULE" \
      --output /absolute/path/result

标准输出为 JSON；目录包含原始 original.svg、实际渲染 frame.png、result.json。
原文不被清洗覆盖；安全检查未通过时只保存 original.svg.txt 文本和判定，不执行或渲染。
必须按 status 读取结果，不能用进程退出 0 当作画作通过。
normal 是所有已实现规则通过，degraded 是违反规则，error 是暂不支持或程序/渲染失败。
error 不应触发画作异常保护。CLI 必须提供固定、经人工认可的 reference，不能用候选自身作参考。

    node --test ops/pelican-check/rules.test.mjs
    node ops/pelican-check/verify.mjs \
      --reference ops/pelican-check/fixtures/accepted.svg \
      --browser-root "$BROWSER_ROOT" \
      --browser-module "$BROWSER_MODULE" \
      --output /absolute/path/verification

## 判定方法

- 严格 XML、1200×900、受限元素/属性、局部引用解析、引用环/体积/复杂度限制。
- 保留 SMIL，展开本地 use 引用；不以 ID、标题、注释或关键词判分。
- 在关闭脚本的 sandbox iframe 渲染；CSP 和请求拦截共同禁网。
- 17 个动画时刻测量实际变换后的几何、继承样式、可见性和遮挡。
- 检查车轮、连通车架、白色鸟身、长暖色喙、喉囊、相反的双脚圆周轨迹、脚踏/腿/曲柄同步。
- 辐条远端轨迹检查转动；身体起伏、背景左移、动画无限重复。
- 参考画面分块色彩/构图差异小于 0.115。这是近似规则，不是美术语义识别。

### 链条为硬门槛

必须同时满足：

1. 看得到后轮齿盘和前牙盘。
2. 闭合细长链路从后齿盘两侧延伸到前牙盘两侧，不能是横线或悬空装饰。
3. 描边至少 2 像素，带周期链节；当前支持闭合 path 配合 dasharray 的画法。
4. 整个采样周期持续可见。
5. 临时移除候选链条后与原帧作像素差分：至少 45% 的路径采样点明显变化，平均对比至少 30。

不加权抵消：其他项再好，缺链、断链、透明链、过细链、遮挡链、悬空链、只闪现或光滑皮带均不能通过。

## 证据与边界

fixtures/accepted.svg 是用户在会话认可的原始 SVG，来源和 SHA 在 fixtures/provenance.json。
prompt.txt 保留原题；链条要求由检查器执行，不改原题后冒充同题验证。

静态几何判分方向参考：
https://github.com/itsryanarmani/benchmark-pelican/blob/696212ad4114a18831240d298ba9fc02f4ebad49/docs/grading.md
本目录为独立实现，不直接使用该项目不支持 SMIL/use 的扫描器。

normal 仅表示通过此版本、此参考的规则，**不是模型身份认证，也不是通用视觉真值**。
同一画面的不同结构、另一种正确链条画法、不同构图都可能误判；匹配这些几何特征的错误图也可能漏过。
反例回归和现有样例校准不等于未知画作上的准确率。暂不支持逐个圆/短线拼接的等价链条画法。
还需更多独立 high 样例、不同写法、对抗图和资源上限验证，再接生产并处理历史记录、存储、原图鉴权、保留期限及账号保护。
托管浏览器仅用于本机开发测试；生产应有独立受限渲染进程及任务级超时/内存限制，不共享管理浏览器。
