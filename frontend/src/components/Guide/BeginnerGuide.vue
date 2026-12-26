<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { apiClient } from '@/api/client'
import GuideScreenshot from './GuideScreenshot.vue'
import { detectClientArchitecture, detectClientPlatform, OFFICIAL_DOWNLOADS, parseClientManifest, resolveClientDownload, type ClientArchitecture, type ClientManifest, type ClientPlatform } from '@/utils/clientDownloads'

withDefaults(defineProps<{ siteName?: string; inheritTheme?: boolean }>(), { siteName: '小红豆', inheritTheme: false })
const platform = ref<ClientPlatform>('other')
const architecture = ref<ClientArchitecture>('x64')
const detected = ref<ClientPlatform>('other')
const manifest = ref<ClientManifest | null>(null)
const imagePreview = ref<{ src: string; alt: string } | null>(null)
const downloadBusy = ref(false)
const downloadError = ref('')
const abort = new AbortController()
const ccDownload = computed(() => resolveClientDownload('ccswitch', platform.value, architecture.value, manifest.value))
const chatDownload = computed(() => resolveClientDownload('chatgpt', platform.value, architecture.value, manifest.value))
const shots = {
  "rechargeMenu": {
    "src": "/tutorial/beginner/screenshots/recharge-entry.png",
    "alt": "登录后左侧高亮充值入口，右侧显示充值金额和兑换码发货说明",
    "caption": "充值实拍 01 · 从左侧「充值【0手续费】」进入",
    "capturedAt": "2026-12-26T11:07:02.192Z",
    "width": 2384,
    "height": 2210
  },
  "redeem": {
    "src": "/tutorial/beginner/screenshots/redeem-form.png",
    "alt": "登录后左侧高亮兑换入口，页面显示兑换码输入框、兑换按钮和当前余额位置",
    "caption": "兑换实拍 · 回左侧「兑换」粘贴兑换码并确认余额",
    "capturedAt": "2026-12-26T11:04:06.732Z",
    "width": 2384,
    "height": 2210
  },
  "products": {
    "src": "/tutorial/beginner/screenshots/recharge-products.png",
    "alt": "购买页的充值金额、订单查询入口，以及购买后需要回本站兑换的公告",
    "caption": "充值实拍 02 · 选择金额，留意兑换码发货说明",
    "capturedAt": "2026-12-26T10:26:29.056Z",
    "width": 1440,
    "height": 1000
  },
  "order": {
    "src": "/tutorial/beginner/screenshots/recharge-order.png",
    "alt": "订单确认页面中填写联系方式、核对购买数量与金额，再点击去支付",
    "caption": "充值实拍 03 · 记住联系方式，方便找回订单和兑换码",
    "capturedAt": "2026-12-26T10:26:29.551Z",
    "width": 544,
    "height": 574
  },
  "downloads": {
    "src": "/tutorial/beginner/screenshots/downloads.jpg",
    "alt": "下载两款软件，安装后打开一次 CC Switch",
    "caption": "实拍 01 · 按系统下载并安装",
    "capturedAt": "2026-12-12T15:41:21.793Z",
    "width": 984,
    "height": 410
  },
  "create": {
    "src": "/tutorial/beginner/screenshots/create-key.jpg",
    "alt": "创建密钥时填写名称，选择 OpenAI 和可用分组",
    "caption": "实拍 02 · 创建密钥的四个位置",
    "capturedAt": "2026-12-12T15:41:51.873Z",
    "width": 524,
    "height": 784
  },
  "import": {
    "src": "/tutorial/beginner/screenshots/keys-import.jpg",
    "alt": "在密钥这一行的操作栏点击导入到 CCS，密钥与个人信息已遮挡",
    "caption": "实拍 03 · 找到这一行的导入按钮",
    "capturedAt": "2026-12-12T15:42:32.239Z",
    "width": 1130,
    "height": 323
  },
  "config": {
    "src": "/tutorial/beginner/screenshots/ccswitch-config.jpg",
    "alt": "CC Switch 的实际 Codex 配置表单，核对 API Key、本站地址与模型",
    "caption": "实拍 04 · 手动配置时核对三个字段",
    "capturedAt": "2026-12-12T15:35:52.097Z",
    "width": 1600,
    "height": 1135
  }
}
const faqs = [
  ['付了款，为什么本站余额还没变？', '购买后收到的是兑换码。请回本站左侧的「兑换」页面，粘贴购买页发放的完整兑换码，再点「兑换」。看到兑换成功和新余额后，额度才算充进当前账户。'],
  ['付完款找不到兑换码，或者不小心关了购买页？', '回到原购买页面，点击「订单查询」，按页面要求使用购买时填写的联系方式或订单信息查找已付款订单，查看发货内容中的卡密 / 兑换码。不要把付款订单号当作兑换码。'],
  ['兑换时提示无效或已使用？', '先检查是否复制了完整兑换码，去掉首尾空格，不要粘贴订单号。提示已使用时，先确认当前登录账号并查看兑换记录和余额；仍有疑问请联系在线客服，勿重复购买。'],
  ['点了导入，没有反应？', '先打开一次 CC Switch，再回本站点击「导入到 CCS」，并允许浏览器打开应用。没有导入按钮时，使用密钥旁的「使用密钥」查看配置说明。'],
  ['提示密钥无效、余额不足或模型不存在？', '先检查账户余额、密钥是否启用，以及分组支持的模型。更换密钥后重新导入；切换供应商后完全退出并重开客户端。'],
  ['Windows 的 .msix 打不开？', '改用上面的「微软商店安装」。MSIX 由 Windows 应用安装程序处理；有依赖或系统版本提示时，按微软说明处理。ARM 电脑请选择 ARM 安装包。'],
  ['在本站充值，会变成 ChatGPT Plus 吗？', '本站额度用于中转 API，和 ChatGPT 账号的 Plus / Pro 订阅分别管理。请进入客户端的 Codex，并使用刚导入的供应商配置。'],
]
function closePreview(event: KeyboardEvent) { if (event.key === 'Escape') imagePreview.value = null }
function navigateSection(event: MouseEvent) {
  if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  const link = event.target instanceof Element ? event.target.closest('a[href^="#"]') : null
  if (!(link instanceof HTMLAnchorElement)) return
  const section = document.getElementById(link.hash.slice(1))
  if (!(event.currentTarget instanceof Element) || !section || !event.currentTarget.contains(section)) return
  event.preventDefault()
  // Keep the route's scroll-to-top behavior from overriding a tutorial jump.
  window.history.replaceState(window.history.state, '', link.hash)
  section.scrollIntoView({ block: 'start', behavior: 'instant' })
}
async function startDownload(event: MouseEvent, download: ReturnType<typeof resolveClientDownload>) {
  if (!download.mirrored) return
  event.preventDefault()
  if (downloadBusy.value) return
  if (!localStorage.getItem('auth_token')) {
    window.location.assign('/login?redirect=%2Fbeginner')
    return
  }
  downloadBusy.value = true
  downloadError.value = ''
  try {
    const { data } = await apiClient.post<{ url: string }>('/client-downloads/tickets', { id: download.id })
    if (data.url !== 'https://downloads.xiaohondou.com/downloads/clients/fetch') throw new Error('invalid download URL')
    window.location.assign(data.url)
  } catch (error) {
    const message = (error as { message?: string }).message
    downloadError.value = message && !message.includes('URL') ? message : '本站下载暂不可用，请稍后再试，或使用下方官方下载。'
  } finally { downloadBusy.value = false }
}
onMounted(async () => {
  detected.value = detectClientPlatform(navigator.userAgent, navigator.platform, navigator.maxTouchPoints)
  platform.value = detected.value
  architecture.value = detected.value === 'windows' ? detectClientArchitecture('', navigator.userAgent) : 'x64'
  const hints = navigator as Navigator & { userAgentData?: { getHighEntropyValues: (hints: string[]) => Promise<{ architecture?: string }> } }
  if (detected.value === 'windows') void hints.userAgentData?.getHighEntropyValues(['architecture']).then(data => { architecture.value = detectClientArchitecture(data.architecture || '', navigator.userAgent) }).catch(() => {})
  document.addEventListener('keydown', closePreview)
  try {
    const response = await fetch('/downloads/clients/manifest.json', { signal: abort.signal, cache: 'no-cache' })
    if (response.ok) manifest.value = parseClientManifest(await response.json())
  } catch { /* Before mirror deployment, official downloads remain available. */ }
})
onBeforeUnmount(() => { abort.abort(); document.removeEventListener('keydown', closePreview) })
</script>

<template>
  <main class="beginner-guide" :class="{ 'guide-theme-inherit': inheritTheme }" @click="navigateSection">
    <header class="guide-hero">
      <div class="guide-eyebrow">QUICK START · CHATGPT / CODEX</div>
      <h1>跟着真实界面，<br><span>完成第一次连接。</span></h1>
      <p>先充值并兑换到余额，再安装软件、创建密钥和导入配置。按下面六步，让 {{ siteName }} 在你的电脑上用起来。</p>
      <div class="guide-hero-bottom"><a class="guide-button" href="#recharge">从充值开始 <span aria-hidden="true">↓</span></a><a href="#redeem" class="guide-text-link">已经购买？看哪里兑换 →</a><span>Mac / Windows<span class="guide-dot">·</span>关键操作均有实拍图</span></div>
      <span class="guide-hero-mark" aria-hidden="true">⌘</span>
    </header>

    <nav class="guide-nav" aria-label="教程步骤">
      <a href="#recharge"><span>01</span> 找到充值入口</a>
      <a href="#redeem"><span>02</span> 兑换到余额</a>
      <a href="#download"><span>03</span> 下载软件</a>
      <a href="#create"><span>04</span> 创建密钥</a>
      <a href="#import"><span>05</span> 导入配置</a>
      <a href="#start"><span>06</span> 开始使用</a>
    </nav>

    <section id="recharge" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">01</span><div><h2>先找到充值入口，购买兑换码</h2><p>完整流程：打开充值页 → 选择金额并付款 → 复制兑换码 → 回本站兑换。</p></div></header>
      <p class="guide-note"><strong>付款后还有一步：</strong>购买页发放的是兑换码，需要回本站兑换，余额才会增加。已经拿到兑换码，可以直接跳到 <a href="#redeem">第二步：兑换到余额</a>；账户已有余额，可以从 <a href="#download">下载软件</a>继续。</p>
      <div class="guide-recharge-part">
        <h3>1. 登录后，在左侧菜单找到「充值」</h3>
        <p>点击左侧靠下的 <a href="/custom/recharge" target="_blank" rel="noopener noreferrer"><strong>充值【0手续费】</strong></a>。手机上先点左上角的菜单按钮，再往下找。付款方式不合适时，也可以查看菜单中的「备用充值（微信）」。</p>
        <a class="guide-button" href="/custom/recharge" target="_blank" rel="noopener noreferrer">打开充值页面 ↗</a>
        <GuideScreenshot v-bind="shots.rechargeMenu" @preview="imagePreview = $event" />
      </div>
      <div class="guide-recharge-part">
        <h3>2. 在购买页选择你需要的金额</h3>
        <p>选择「余额充值」下的金额卡片。价格、库存和可用付款方式以购买页实时显示为准，截图只用于说明操作位置。</p>
        <GuideScreenshot v-bind="shots.products" @preview="imagePreview = $event" />
      </div>
      <div class="guide-recharge-part guide-create-layout">
        <div><h3>3. 填写联系方式，核对后付款</h3><ol class="guide-checklist"><li><span>填写你能记住的联系方式</span><p>按购买页要求填写，之后查找订单和发货内容时会用到。</p></li><li><span>核对金额、数量与支付方式</span><p>确认无误，再点击「去支付」并完成付款。</p></li><li><span>复制付款后发放的兑换码</span><p>在付款完成后的订单页面查看发货内容，复制其中的<strong>卡密 / 兑换码</strong>。如果关掉了页面，回原购买页点右上角「订单查询」，按要求找回订单。</p></li></ol><p class="guide-note"><strong>请保留好订单信息。</strong>兑换时使用的是发货内容中的兑换码；付款订单号和 API 密钥用于其他用途。</p></div>
        <GuideScreenshot v-bind="shots.order" @preview="imagePreview = $event" />
      </div>
    </section>

    <section id="redeem" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">02</span><div><h2>回到本站，把兑换码充进余额</h2><p>购买和兑换在两个页面完成。请先确认登录的是你要充值的本站账号。</p></div></header>
      <ol class="guide-inline-steps"><li><span>1</span><div><strong>打开左侧「兑换」</strong><p>返回 {{ siteName }}，点击左侧「兑换」，进入兑换码页面。</p></div></li><li><span>2</span><div><strong>粘贴兑换码，点「兑换」</strong><p>把购买后收到的完整兑换码粘贴到输入框，检查首尾空格后提交。</p></div></li><li><span>3</span><div><strong>看到成功，再核对余额</strong><p>查看页面上方「当前余额」及下方兑换记录，确认额度已加到当前账号。</p></div></li></ol>
      <GuideScreenshot v-bind="shots.redeem" @preview="imagePreview = $event" />
      <a class="guide-button guide-text-link" href="/redeem" target="_blank" rel="noopener noreferrer">打开兑换码页面 ↗</a>
      <p class="guide-note"><strong>付完款但余额没变化？</strong>先确认兑换码是否已经兑换成功。兑换失败或提示已使用时，核对当前账号、兑换记录及余额；仍有疑问可联系 <a href="/support">在线客服</a>，并提供订单信息和打码截图。</p>
    </section>

    <section id="download" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">03</span><div><h2>先装好这两款软件</h2><p>CC Switch 负责管理配置，ChatGPT / Codex 负责日常使用。</p></div></header>
      <div class="guide-os"><span>{{ detected === 'other' ? '选择你的电脑系统' : '已识别你的系统' }}</span><div role="group" aria-label="选择电脑系统"><button type="button" :aria-pressed="platform === 'macos'" @click="platform = 'macos'">Mac</button><button type="button" :aria-pressed="platform === 'windows'" @click="platform = 'windows'">Windows</button></div><select v-if="platform === 'windows'" v-model="architecture" aria-label="Windows 处理器"><option value="x64">Intel / AMD</option><option value="arm64">ARM</option></select></div>
      <div class="guide-downloads">
        <div class="guide-download"><span class="guide-app-icon" aria-hidden="true">✳</span><h3>CC Switch</h3><p>把 API 地址和密钥交给它管理。</p><a :href="ccDownload.url" class="guide-button" :aria-disabled="downloadBusy" :target="ccDownload.mirrored ? undefined : '_blank'" rel="noopener noreferrer" data-testid="ccswitch-download" @click="startDownload($event, ccDownload)">{{ downloadBusy ? '正在准备下载…' : ccDownload.label + ' ↓' }}</a><small>{{ ccDownload.mirrored ? manifest?.ccswitch_version + ' · 本站下载' : 'Mac 选 .dmg，Windows 选 .msi' }}<a :href="OFFICIAL_DOWNLOADS.ccswitch" target="_blank" rel="noopener noreferrer">官方下载 ↗</a></small></div>
        <div class="guide-download"><span class="guide-app-icon guide-app-codex" aria-hidden="true">⌘</span><h3>ChatGPT / Codex</h3><p>安装后进入客户端里的 Codex 使用。</p><a :href="chatDownload.url" class="guide-button" :aria-disabled="downloadBusy" :target="chatDownload.mirrored ? undefined : '_blank'" rel="noopener noreferrer" data-testid="chatgpt-download" @click="startDownload($event, chatDownload)">{{ downloadBusy ? '正在准备下载…' : chatDownload.label + ' ↓' }}</a><small>{{ chatDownload.mirrored ? '本站下载 · ' + (platform === 'windows' ? '完整 MSIX 安装包' : 'DMG 安装包') : '官方渠道下载' }}<a :href="OFFICIAL_DOWNLOADS.chatgpt" target="_blank" rel="noopener noreferrer">官方下载 ↗</a><a v-if="platform === 'windows'" :href="OFFICIAL_DOWNLOADS.chatgptWindows" target="_blank" rel="noopener noreferrer">微软商店安装 ↗</a></small></div>
      </div>
      <p v-if="downloadError" role="alert" class="guide-note">{{ downloadError }}</p>
      <p v-if="ccDownload.mirrored || chatDownload.mirrored" class="guide-note">本站下载需要登录。遇到下载次数或流量限制时，可以选择「官方下载」；下载中断后请重新点击。</p>
      <div class="guide-install"><p><strong>Mac</strong>打开 .dmg，将图标拖进「应用程序」，安装后先打开一次 CC Switch。新版 ChatGPT Mac 客户端适用于 Apple 芯片。</p><p><strong>Windows</strong>CC Switch 双击 .msi 安装；ChatGPT 可从微软商店或完整 .msix 安装。ARM 电脑在上方选择 ARM。</p></div>
      <p v-if="platform === 'macos'" class="guide-small">Intel Mac 可使用 <a href="https://learn.chatgpt.com/docs/codex/cli" target="_blank" rel="noopener noreferrer">Codex CLI</a>；CC Switch 的 Mac 安装包通用。</p>
      <GuideScreenshot v-bind="shots.downloads" @preview="imagePreview = $event" />
    </section>

    <section id="create" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">04</span><div><h2>给自己创建一把 API 密钥</h2><p>密钥决定连接哪个分组、可以使用哪些模型。</p></div></header>
      <div class="guide-create-layout">
        <div><ol class="guide-checklist"><li><span>登录并检查额度</span><p>登录 {{ siteName }}，确认账户有可用额度。需要充值时，回到 <a href="#recharge">充值和兑换步骤</a>。</p></li><li><span>打开「API 密钥」</span><p>进入 <a href="/keys">API 密钥</a>，点击右上角「创建密钥」。已有合适的密钥，可以直接继续下一步。</p></li><li><span>填写名称，选择厂商和分组</span><p>名称可以填「我的 Codex」。厂商选 <strong>OpenAI</strong>，再选支持 OpenAI / Codex 的可用分组，最后点「创建」。</p></li></ol><div class="guide-note"><strong>先确认分组。</strong>示例中的分组仅用来展示位置，具体可用模型和价格以 <a href="/custom-model-plaza">模型广场</a>及你的账户权限为准。</div><a class="guide-text-link" href="/keys">打开 API 密钥页面 ↗</a></div>
        <GuideScreenshot v-bind="shots.create" @preview="imagePreview = $event" />
      </div>
    </section>

    <section id="import" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">05</span><div><h2>点一下，把配置导入 CC Switch</h2><p>地址和密钥一起导入，省去来回复制。</p></div></header>
      <ol class="guide-inline-steps"><li><span>1</span><div><strong>找到刚创建的密钥</strong><p>确认这一行的分组适合 Codex。</p></div></li><li><span>2</span><div><strong>点击「导入到 CCS」</strong><p>不同版本也可能显示「导入到 CC Switch」。</p></div></li><li><span>3</span><div><strong>允许打开应用并确认导入</strong><p>电脑先打开一次 CC Switch，浏览器提示时允许打开。</p></div></li></ol>
      <GuideScreenshot v-bind="shots.import" @preview="imagePreview = $event" />
      <p class="guide-note"><strong>按钮没出现？</strong>点击同一行的「使用密钥」，按配置说明填写本站地址和密钥。Claude、Gemini 分组使用对应工具。</p>
    </section>

    <section id="start" class="guide-step">
      <header class="guide-step-heading"><span class="guide-number">06</span><div><h2>启用本站配置，发出第一句问候</h2><p>导入完成后，让客户端加载新的配置。</p></div></header>
      <ol class="guide-checklist"><li><span>在 CC Switch 里打开 Codex</span><p>找到刚导入的「{{ siteName }}」配置，按当前版本选择「使用」「启用」或「设为默认」，确认使用的是本站配置。</p></li><li><span>完全退出并重新打开客户端</span><p>Mac 使用 <kbd>⌘ Q</kbd> 退出；Windows 检查托盘中是否仍在运行。重新打开 ChatGPT / Codex，让配置生效。</p></li><li><span>进入 Codex，新建对话</span><p>按提示完成首次设置，选择分组支持的模型，发一句「你好」测试。</p></li></ol>
      <details class="guide-manual"><summary>需要手动填写？对照这张实际界面</summary><div class="guide-manual-content"><p>在 CC Switch 的 <strong>Codex</strong> 页面添加或编辑供应商，核对 API Key、API 请求地址和默认模型。下面是本机实际表单，截图中的示例配置未保存，也未填写真实密钥。</p><div class="guide-address"><span>本站 API 地址</span><code>https://xiaohondou.com/v1</code></div><p class="guide-small">默认模型按你的分组可用列表填写。示例为 gpt-6.1-sol；你安装的版本可能显示不同布局。</p><GuideScreenshot v-bind="shots.config" @preview="imagePreview = $event" /></div></details>
      <div class="guide-success"><span aria-hidden="true">✓</span><div><h3>收到回复后，回本站确认一下</h3><p>打开 <a href="/usage">使用记录</a>，核对刚才的时间、模型和费用。本站额度用于 API，ChatGPT 聊天区的 Plus / Pro 订阅单独管理。</p></div></div>
    </section>

    <section class="guide-help"><div class="guide-eyebrow">NEED A HAND?</div><h2>遇到问题，先看这几项</h2><details v-for="[question, answer] in faqs" :key="question"><summary>{{ question }}</summary><p>{{ answer }}</p></details><div class="guide-contact"><div><strong>还没连接成功？</strong><p>联系在线客服，附电脑系统、报错文字和打码截图。请保管好完整密钥、密码和验证码。</p></div><a class="guide-button guide-button-secondary" href="/support">在线客服 ↗</a></div></section>
    <footer>截图来自本站和本机 CC Switch，拍摄时间见各图。软件界面以你安装的版本为准。<a :href="OFFICIAL_DOWNLOADS.ccswitch" target="_blank" rel="noopener noreferrer">CC Switch 官方</a> · <a :href="OFFICIAL_DOWNLOADS.chatgpt" target="_blank" rel="noopener noreferrer">ChatGPT 官方</a></footer>
    <div v-if="imagePreview" class="guide-image-modal" role="dialog" aria-modal="true" :aria-label="imagePreview.alt" @click.self="imagePreview = null"><button type="button" aria-label="关闭大图" @click="imagePreview = null">关闭 × <kbd>Esc</kbd></button><img :src="imagePreview.src" :alt="imagePreview.alt"></div>
  </main>
</template>

<style scoped>
.beginner-guide{--g-text:#223c35;--g-muted:#71817a;--g-border:#dfe8e1;--g-card:#fff;--g-note:#f2f7f2;--g-accent:#177a67;max-width:1000px;margin:0 auto;color:var(--g-text);font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;font-size:14px;line-height:1.85}.beginner-guide *{box-sizing:border-box}.guide-hero{position:relative;overflow:hidden;border:1px solid var(--g-border);border-radius:22px;background:linear-gradient(120deg,#eef7f0,#f8f8ec);padding:38px 42px}.guide-eyebrow{color:var(--g-accent);font-size:10px;font-weight:650;letter-spacing:.15em;margin-bottom:15px}h1{position:relative;font-size:39px;line-height:1.35;letter-spacing:-.045em;font-weight:700;margin:0;z-index:1}h1 span{color:var(--g-accent)}.guide-hero>p{position:relative;max-width:480px;color:var(--g-muted);font-size:13px;margin:18px 0 23px;z-index:1}.guide-hero-bottom{position:relative;display:flex;align-items:center;flex-wrap:wrap;gap:12px 20px;z-index:1}.guide-hero-bottom>span{font-size:10px;color:var(--g-muted)}.guide-dot{padding:0 8px}.guide-hero-mark{position:absolute;right:58px;top:30px;font-size:180px;line-height:1;color:#c9deca;transform:rotate(-10deg);font-weight:200;opacity:.65;pointer-events:none}.guide-nav{display:grid;grid-template-columns:repeat(4,1fr);gap:8px;margin:22px 0 7px}.guide-nav a{display:flex;align-items:center;gap:9px;padding:11px 13px;border:1px solid var(--g-border);border-radius:9px;color:var(--g-text);font-size:11px;background:var(--g-card);white-space:nowrap}.guide-nav a:hover{border-color:var(--g-accent);text-decoration:none;background:var(--g-note)}.guide-nav span{font-size:10px;color:var(--g-accent);font-variant-numeric:tabular-nums}.guide-step{padding:35px 0 38px;border-bottom:1px solid var(--g-border);scroll-margin-top:110px}.guide-step-heading{display:flex;gap:13px;align-items:flex-start;margin-bottom:24px}.guide-number{display:grid;place-items:center;flex-shrink:0;width:35px;height:35px;margin-top:2px;border:1px solid var(--g-border);border-radius:50%;background:var(--g-note);color:var(--g-accent);font-size:11px;font-weight:650}h2{font-size:23px;line-height:1.5;font-weight:650;letter-spacing:-.025em;margin:0}h3{font-size:17px;line-height:1.5;font-weight:650;margin:0}.guide-step-heading p{margin:6px 0 0;color:var(--g-muted);font-size:12px}p{margin:12px 0}a{color:var(--g-accent);text-decoration:none}a:hover{text-decoration:underline}.guide-button{display:inline-flex;align-items:center;justify-content:center;gap:18px;padding:10px 17px;border:1px solid var(--g-accent);border-radius:8px;background:var(--g-accent);color:#fff;font-size:12px;font-weight:550;min-height:40px}.guide-button:hover{text-decoration:none;filter:brightness(1.08)}.guide-button-secondary{background:var(--g-card);color:var(--g-accent);border-color:var(--g-border)}.guide-os{display:flex;align-items:center;gap:12px;flex-wrap:wrap;font-size:11px;color:var(--g-muted);margin-bottom:17px}.guide-os>div{display:flex;padding:3px;border:1px solid var(--g-border);border-radius:8px;background:var(--g-note)}.guide-os button{padding:4px 17px;min-height:29px;background:transparent;border:0;border-radius:5px;color:var(--g-muted);cursor:pointer;font-size:11px}.guide-os button[aria-pressed=true]{background:var(--g-card);color:var(--g-accent);box-shadow:0 1px 4px #203d3510;font-weight:600}.guide-os select{background:var(--g-card);border:1px solid var(--g-border);border-radius:6px;padding:7px 9px;color:var(--g-text);font-size:11px}.guide-downloads{display:grid;grid-template-columns:1fr 1fr;gap:15px}.guide-download{position:relative;border:1px solid var(--g-border);border-radius:13px;padding:23px;background:var(--g-card)}.guide-app-icon{float:right;display:grid;place-items:center;width:41px;height:41px;border:1px solid var(--g-border);border-radius:11px;background:#fff4e8;color:#d08442;font-size:26px}.guide-app-codex{background:var(--g-note);color:var(--g-accent);font-size:25px}.guide-download p{font-size:12px;color:var(--g-muted);margin:8px 0 19px}.guide-download small{display:flex;gap:4px 12px;flex-wrap:wrap;font-size:10px;color:var(--g-muted);margin-top:11px}.guide-note{font-size:12px;color:var(--g-muted);line-height:1.9;background:var(--g-note);border-left:3px solid #8cbca1;padding:12px 15px;border-radius:0 8px 8px 0;margin:19px 0 0}.guide-note strong{color:var(--g-text)}.guide-install{display:grid;grid-template-columns:1fr 1fr;gap:22px;margin-top:16px}.guide-install p{font-size:11px;color:var(--g-muted);margin:0}.guide-install strong{display:block;font-size:11px;color:var(--g-text);margin-bottom:4px}.guide-small{font-size:11px;color:var(--g-muted);margin:13px 0 0}.guide-create-layout{display:grid;grid-template-columns:1.05fr 1fr;gap:42px;align-items:start}.guide-create-layout>.screenshot{margin-top:0}.guide-checklist{padding-left:25px;margin:0}.guide-checklist li{padding-left:6px;margin:0 0 21px}.guide-checklist li::marker{color:var(--g-accent);font-size:12px;font-weight:650}.guide-checklist li>span{font-size:14px;font-weight:600}.guide-checklist p{color:var(--g-muted);font-size:12px;margin:6px 0 0}.guide-checklist li:last-child{margin-bottom:0}.guide-text-link{display:inline-flex;margin-top:20px;font-size:12px}.guide-inline-steps{display:grid;grid-template-columns:repeat(3,1fr);gap:16px;list-style:none;padding:0;margin:0}.guide-inline-steps li{display:flex;gap:10px;padding:15px 13px;border:1px solid var(--g-border);border-radius:10px;background:var(--g-card)}.guide-inline-steps li>span{flex-shrink:0;display:grid;place-items:center;width:22px;height:22px;border-radius:50%;background:var(--g-note);color:var(--g-accent);font-size:10px}.guide-inline-steps strong{display:block;font-size:12px;line-height:1.6;font-weight:600}.guide-inline-steps p{font-size:11px;line-height:1.8;color:var(--g-muted);margin:5px 0 0}.guide-manual{margin-top:25px;border:1px solid var(--g-border);border-radius:11px;background:var(--g-card);overflow:hidden}.guide-manual>summary{padding:15px 18px;background:var(--g-note);font-size:12px;font-weight:550;cursor:pointer}.guide-manual-content{padding:18px}.guide-manual-content>p{font-size:12px;color:var(--g-muted);margin-top:0}.guide-address{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;padding:12px 14px;border:1px solid var(--g-border);border-radius:7px;font-size:11px}.guide-address span{color:var(--g-muted)}code{font-family:ui-monospace,SFMono-Regular,Consolas,monospace;font-size:12px;overflow-wrap:anywhere}.guide-success{display:flex;align-items:flex-start;gap:15px;margin-top:26px;padding:22px;border:1px solid #d4e6d9;border-radius:12px;background:var(--g-note)}.guide-success>span{display:grid;place-items:center;flex-shrink:0;width:30px;height:30px;border-radius:50%;background:var(--g-accent);color:#fff;font-size:15px}.guide-success h3{font-size:15px}.guide-success p{font-size:12px;color:var(--g-muted);margin:7px 0 0}kbd{font-size:11px;border:1px solid var(--g-border);border-radius:4px;padding:1px 5px;background:var(--g-note)}.guide-help{padding:35px 0 25px}.guide-help .guide-eyebrow{margin-bottom:7px}.guide-help h2{font-size:21px;margin-bottom:18px}.guide-help details{padding:14px 0;border-bottom:1px solid var(--g-border);font-size:12px}.guide-help summary{cursor:pointer;font-weight:550}.guide-help details p{color:var(--g-muted);margin:8px 0 0}.guide-contact{display:flex;align-items:center;justify-content:space-between;gap:20px;margin-top:26px;padding:20px 22px;border:1px solid var(--g-border);border-radius:12px;background:var(--g-card)}.guide-contact strong{font-size:14px}.guide-contact p{font-size:11px;color:var(--g-muted);margin:6px 0 0;max-width:580px}.guide-contact .guide-button{white-space:nowrap;font-size:11px}footer{border-top:1px solid var(--g-border);padding:17px 0 22px;color:var(--g-muted);font-size:10px;line-height:1.9}footer>a{margin-left:8px}.guide-image-modal{position:fixed;inset:0;background:#101c28ed;z-index:250;display:flex;align-items:center;justify-content:center;padding:60px 28px;overflow:auto}.guide-image-modal>img{max-width:1400px;width:auto;max-height:85vh;max-width:100%;object-fit:contain;border-radius:9px;box-shadow:0 16px 60px #0003}.guide-image-modal>button{position:fixed;right:24px;top:18px;background:#ffffff15;border:1px solid #ffffff40;border-radius:7px;padding:7px 14px;color:#fff;cursor:pointer;font-size:12px}.guide-image-modal kbd{background:#ffffff10;border-color:#ffffff30;margin-left:8px;font-size:9px}button:focus-visible,a:focus-visible,summary:focus-visible,select:focus-visible{outline:3px solid #6aaa99;outline-offset:3px}
.dark .beginner-guide.guide-theme-inherit{--g-text:#e0ebe4;--g-muted:#a2b4a9;--g-border:#334a3e;--g-card:#192d24;--g-note:#223b2e;--g-accent:#8bceb0}.dark .beginner-guide.guide-theme-inherit .guide-hero{background:linear-gradient(120deg,#223d2d,#2c3d2a)}.dark .beginner-guide.guide-theme-inherit .guide-hero-mark{color:#4d7659;opacity:.45}.dark .beginner-guide.guide-theme-inherit .guide-button:not(.guide-button-secondary){color:#152a20}.dark .beginner-guide.guide-theme-inherit .guide-app-icon:not(.guide-app-codex){background:#3c3429;color:#e1ab73}.dark .beginner-guide.guide-theme-inherit .guide-success{border-color:var(--g-border)}.dark .beginner-guide.guide-theme-inherit .guide-success>span{color:#142d21}
.guide-nav{grid-template-columns:repeat(3,minmax(0,1fr))}.guide-hero-bottom>.guide-text-link{margin:0}.guide-recharge-part{margin-top:28px}.guide-recharge-part>p{font-size:12px;color:var(--g-muted)}.guide-recharge-part .guide-checklist{margin-top:20px}.guide-recharge-part .guide-checklist li>span{font-size:13px}
@media(max-width:760px){.guide-create-layout{grid-template-columns:1fr;gap:24px}.guide-create-layout>.screenshot{max-width:480px;width:100%;justify-self:center}.guide-inline-steps{grid-template-columns:1fr;gap:9px}.guide-inline-steps li{padding:13px 15px}.guide-hero-mark{right:15px;opacity:.35}}
@media(max-width:640px){.beginner-guide{font-size:13px}.guide-hero{padding:28px 24px;border-radius:17px}.guide-eyebrow{font-size:9px;letter-spacing:.1em;margin-bottom:12px}h1{font-size:30px}.guide-hero>p{font-size:12px;max-width:100%;margin:16px 0 20px}.guide-hero-mark{font-size:135px;right:15px;top:26px;opacity:.25}.guide-hero-bottom{gap:10px}.guide-hero-bottom>span{font-size:9px}.guide-nav{grid-template-columns:1fr 1fr;gap:8px;margin-top:18px}.guide-nav a{padding:9px 12px;font-size:11px}.guide-step{padding:27px 0 30px;scroll-margin-top:125px}.guide-step-heading{gap:10px;margin-bottom:20px}.guide-number{width:29px;height:29px;font-size:10px}h2{font-size:20px}.guide-step-heading p{font-size:11px}.guide-downloads{grid-template-columns:1fr;gap:12px}.guide-download{padding:20px}.guide-download h3{font-size:16px}.guide-install{grid-template-columns:1fr;gap:13px}.guide-note{font-size:11px;padding:11px 13px}.guide-checklist li>span{font-size:13px}.guide-checklist p{font-size:12px}.guide-checklist li{margin-bottom:19px}.guide-contact{align-items:flex-start;flex-direction:column;gap:14px;padding:18px}.guide-success{padding:18px;gap:11px}.guide-success h3{font-size:14px}.guide-success p{font-size:11px}.guide-image-modal{padding:58px 8px}.guide-image-modal>button{right:12px;top:14px}footer{font-size:9px}.guide-manual-content{padding:14px}}
@media print{.guide-hero{background:#fff}.guide-nav,.guide-image-modal{display:none}.guide-step{break-inside:avoid}.guide-create-layout{display:block}.guide-create-layout>.screenshot{max-width:400px}.guide-download{break-inside:avoid}}
</style>
