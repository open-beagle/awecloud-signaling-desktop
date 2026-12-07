<template>
  <div class="permissions-page">
    <div class="eyebrow">macOS · 本机配置</div>
    <h1>系统权限</h1>
    <p class="intro">Signal 仅为访问受授权资源配置本机网络入口。点击右侧按钮后，macOS 会显示自己的管理员授权窗口；应用不会读取或保存管理员密码。</p>

    <div class="summary" :class="{ ready: allReady }" role="status" aria-live="polite">
      <div>
        <strong>{{ summaryTitle }}</strong>
        <small>{{ allReady ? '这仅代表本机配置；请到 Web 页面核对登录、证书和 P2P。' : '完成后重新检测，再到 Web 页面确认资源与 P2P 状态。' }}</small>
      </div>
      <span class="count">{{ readyCount }} / 2 已就绪</span>
    </div>

    <div class="section-head"><h2>访问 Web 必需</h2><small>由用户主动授权</small></div>
    <div class="rows">
      <div class="row">
        <div class="icon" aria-hidden="true">↔</div>
        <div class="description">
          <strong>本机 HTTPS 辅助服务</strong>
          <small>仅监听 127.0.0.1:443，并转发给普通用户运行的 Desktop；安装需要一次管理员授权。</small>
          <small v-if="bridge?.reason && !bridge.ready" class="reason">{{ bridge.reason }}</small>
        </div>
        <span class="status" :class="{ ready: bridge?.ready }">{{ bridgeText }}</span>
        <el-button type="primary" :plain="!!bridge?.service_registered" :disabled="!!bridge?.ready || !bridge?.supported || !!busy" :loading="busy === 'bridge'" @click="handleBridge">
          {{ bridge?.service_registered ? '修复辅助服务' : '安装并授权' }}
        </el-button>
      </div>
      <div class="row">
        <div class="icon" aria-hidden="true">⌕</div>
        <div class="description">
          <strong>精确域名解析</strong>
          <small>只把已授权 Web 域名交给本机 DNS；写入或更新 macOS resolver 时需要管理员授权。</small>
          <small v-if="dnsStatus?.reason && !dnsStatus.ready" class="reason">{{ dnsStatus.reason }}</small>
        </div>
        <span class="status" :class="{ ready: dnsStatus?.ready }">{{ dnsText }}</span>
        <el-button type="primary" :disabled="!!dnsStatus?.ready || !dnsStatus?.supported || !!busy" :loading="busy === 'dns'" @click="handleDNS">启用并授权</el-button>
      </div>
    </div>

    <div class="section-head"><h2>按需配置</h2><small>不影响当前 Web 入口</small></div>
    <div class="rows">
      <div class="row optional-row">
        <div class="icon" aria-hidden="true">◇</div>
        <div class="description">
          <strong>其他资源本地地址</strong>
          <small>使用 SSH/Kubernetes 等需要独立本地地址的资源时，macOS 可能要求授权添加 loopback 别名。</small>
        </div>
        <span class="status optional">尚未需要</span>
        <el-button type="primary" plain @click="showOptionalHelp">了解何时授权</el-button>
      </div>
    </div>

    <div class="note"><strong>这些不是系统授权：</strong>登录账号、P2P 直连和代理规则属于连接与配置状态。Signal 不要求屏幕录制、麦克风、摄像头或辅助功能权限。</div>
    <div v-if="actionError" class="action-error" role="alert">{{ actionError }}</div>
    <div class="footer-actions">
      <el-button type="primary" plain :loading="busy === 'check'" :disabled="!!busy && busy !== 'check'" @click="() => refresh()">重新检测</el-button>
      <el-button link type="primary" @click="showInstructions">查看操作说明</el-button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  EnsureSystemDNSConfigured,
  GetMacOSHTTPSBridgeStatus,
  GetMacOSWebDNSStatus,
  RepairMacOSHTTPSBridge
} from '../../bindings/github.com/open-beagle/awecloud-signaling-desktop/internal/app/app'
import type { MacOSHTTPSBridgeStatus, MacOSWebDNSStatus } from '../../bindings/github.com/open-beagle/awecloud-signaling-desktop/internal/app/models'

const bridge = ref<MacOSHTTPSBridgeStatus | null>(null)
const dnsStatus = ref<MacOSWebDNSStatus | null>(null)
const busy = ref<'check' | 'bridge' | 'dns' | ''>('')
const actionError = ref('')
const readyCount = computed(() => Number(!!bridge.value?.ready) + Number(!!dnsStatus.value?.ready))
const allReady = computed(() => readyCount.value === 2)
const summaryTitle = computed(() => {
  if (bridge.value && !bridge.value.supported) return '当前系统不适用 macOS 权限配置'
  return allReady.value ? '必要配置已就绪' : `还需完成 ${2 - readyCount.value} 项必要配置`
})
const bridgeText = computed(() => {
  if (!bridge.value) return '待检测'
  if (!bridge.value.supported) return '不适用'
  if (bridge.value.ready) return '已就绪'
  return bridge.value.service_registered ? '已注册 · 待就绪' : '未安装 · 待授权'
})
const dnsText = computed(() => {
  if (!dnsStatus.value) return '待检测'
  if (!dnsStatus.value.supported) return '不适用'
  if (dnsStatus.value.ready) return '已就绪'
  if (!dnsStatus.value.domain_count) return '等待 Web 资源同步'
  return `${dnsStatus.value.configured_domains} / ${dnsStatus.value.domain_count} 已配置`
})

const refresh = async (clearError = true) => {
  if (busy.value && busy.value !== 'check') return
  busy.value = 'check'
  if (clearError) actionError.value = ''
  try {
    const [bridgeResult, dnsResult] = await Promise.all([GetMacOSHTTPSBridgeStatus(), GetMacOSWebDNSStatus()])
    bridge.value = bridgeResult || null
    dnsStatus.value = dnsResult || null
  } catch (error: any) {
    bridge.value = null
    dnsStatus.value = null
    actionError.value = error?.message || '检测本机配置失败，请重试'
  } finally {
    busy.value = ''
  }
}

const handleBridge = async () => {
  try {
    await ElMessageBox.confirm('macOS 将显示管理员授权窗口，仅安装或修复监听 127.0.0.1:443 的本机辅助服务。Signal 不会读取管理员密码。', '安装本机 HTTPS 辅助服务', {
      confirmButtonText: '继续授权', cancelButtonText: '取消', type: 'warning'
    })
  } catch { return }
  busy.value = 'bridge'
  actionError.value = ''
  try {
    bridge.value = await RepairMacOSHTTPSBridge()
  } catch (error: any) {
    actionError.value = error?.message || '辅助服务安装失败'
  } finally {
    busy.value = ''
    await refresh(false)
  }
  if (!actionError.value && bridge.value?.ready) ElMessage.success('本机 HTTPS 辅助服务已就绪')
}

const handleDNS = async () => {
  try {
    await ElMessageBox.confirm('macOS 将显示管理员授权窗口，仅写入当前账号受管域名的 resolver。资源列表变化后可能需要再次授权。', '启用精确域名解析', {
      confirmButtonText: '继续授权', cancelButtonText: '取消', type: 'warning'
    })
  } catch { return }
  busy.value = 'dns'
  actionError.value = ''
  try {
    await EnsureSystemDNSConfigured()
  } catch (error: any) {
    actionError.value = error?.message || '精确域名解析配置失败'
  } finally {
    busy.value = ''
    await refresh(false)
  }
  if (!actionError.value && dnsStatus.value?.ready) ElMessage.success('精确域名解析已就绪')
}

const showOptionalHelp = () => ElMessageBox.alert('Web 访问不需要此项。仅在使用需要 127.1.x.x 本地地址的 SSH/Kubernetes 资源时，系统才可能请求管理员授权。', '其他资源本地地址', { confirmButtonText: '知道了' })
const showInstructions = () => ElMessageBox.alert('先安装完整的 Signal Desktop macOS 包，再登录并在本页逐项检测、授权。完成后到 Web 页面用原 HTTPS 域名打开资源，核对证书和 P2P／中继状态。拒绝授权可稍后重试；不要在 Signal 页面输入管理员密码，也不要忽略浏览器证书警告。', '安装与使用说明', { confirmButtonText: '知道了' })

onMounted(() => { void refresh() })
</script>

<style scoped>
.permissions-page{width:min(100%,1080px);margin:0 auto;padding:32px clamp(18px,4vw,56px);color:#253044}
.eyebrow{font-size:12px;letter-spacing:.08em;color:#6a81a2;text-transform:uppercase}
h1{font-size:27px;margin:5px 0;color:#172b47}h2{font-size:17px;margin:0;color:#1f3656}
p{margin:0;color:#6b7788}.intro{max-width:760px;line-height:1.6}
.summary{display:flex;align-items:center;justify-content:space-between;gap:16px;margin:24px 0;background:#fff;border:1px solid #dfe6ef;border-radius:12px;padding:18px 20px;box-shadow:0 5px 25px #263c5d0a}
.summary strong{font-size:17px;color:#24426b}.summary small{display:block;color:#7a8798;margin-top:4px}.count{font-weight:750;color:#aa6a11;white-space:nowrap}.summary.ready .count{color:#2e8b57}
.section-head{display:flex;justify-content:space-between;align-items:center;margin:30px 0 12px}.section-head small{color:#8a96a5}
.rows{border:1px solid #dfe6ef;border-radius:11px;overflow:hidden;background:#fff}
.row{display:grid;grid-template-columns:42px minmax(0,1fr) 120px 150px;gap:16px;align-items:center;padding:17px 19px;border-top:1px solid #e7ebf0}.row:first-child{border-top:0}
.icon{display:grid;place-items:center;background:#eaf2ff;color:#2b65ab;width:39px;height:39px;border-radius:9px;font-size:19px}
.description{min-width:0}.description strong{display:block;font-size:14px;color:#203550}.description small{display:block;color:#738195;margin-top:3px;line-height:1.45}.description .reason{color:#ad6b15}
.status{font-size:12px;color:#ad6b15}.status.ready{color:#29865d}.status.optional{color:#738195}
.row :deep(.el-button){min-width:138px;justify-self:end}.note{margin-top:18px;padding:15px 18px;border-left:3px solid #5d8cc5;background:#ecf4ff;color:#516880}.note strong{color:#2e4f75}
.action-error{margin-top:14px;color:#b42318}.footer-actions{display:flex;gap:10px;align-items:center;margin-top:22px;flex-wrap:wrap}
@media(max-width:760px){.permissions-page{padding:24px 15px}.row{grid-template-columns:40px 1fr;gap:9px 14px}.row .status,.row :deep(.el-button){grid-column:2;justify-self:start}.summary{align-items:flex-start}}
</style>
