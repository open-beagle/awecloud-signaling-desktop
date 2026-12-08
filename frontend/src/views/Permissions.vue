<template>
  <div class="permissions-page">
    <div class="page-header">
      <div class="header-left">
        <h2>系统权限</h2>
        <p>为已授权资源配置本机网络入口；管理员密码只输入在 macOS 系统窗口。</p>
      </div>
      <div class="header-right">
        <el-tooltip content="重新检测本机授权配置" placement="bottom">
          <el-button :icon="Refresh" circle aria-label="重新检测本机授权配置" :loading="busy === 'check'" :disabled="!!busy && busy !== 'check'" @click="() => refresh()" />
        </el-tooltip>
        <el-tooltip content="操作说明" placement="bottom">
          <el-button :icon="QuestionFilled" circle aria-label="操作说明" @click="showInstructions" />
        </el-tooltip>
      </div>
    </div>

    <div class="permissions-content">

    <div class="summary" :class="{ ready: allAuthorized }" role="status" aria-live="polite">
      <div>
        <strong>{{ summaryTitle }}</strong>
        <small>完成后到 Web 页面核对登录、证书和 P2P 通道；已授权不代表当前链路已就绪。</small>
      </div>
      <span class="count">{{ authorizedCount }} / 2 已授权</span>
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
        <div class="permission-state">
          <span class="status" :class="{ ready: bridgeAuthorized }">{{ bridgeText }}</span>
          <el-button v-if="bridgeNeedsAuthorization" type="primary" :disabled="!!busy" :loading="busy === 'bridge'" @click="handleBridge">安装并授权</el-button>
        </div>
      </div>
      <div class="row">
        <div class="icon" aria-hidden="true">⌕</div>
        <div class="description">
          <strong>精确域名解析</strong>
          <small>只把已授权 Web 域名交给本机 DNS；写入或更新 macOS resolver 时需要管理员授权。</small>
          <small v-if="dnsStatus?.reason && !dnsStatus.ready" class="reason">{{ dnsStatus.reason }}</small>
        </div>
        <div class="permission-state">
          <span class="status" :class="{ ready: dnsAuthorized }">{{ dnsText }}</span>
          <el-button v-if="dnsNeedsAuthorization" type="primary" :disabled="!!busy" :loading="busy === 'dns'" @click="handleDNS">启用并授权</el-button>
        </div>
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
        <div class="permission-state">
          <span class="status optional">尚未需要</span>
          <el-button plain @click="showOptionalHelp">了解何时授权</el-button>
        </div>
      </div>
    </div>

    <div class="note"><strong>这些不是系统授权：</strong>登录账号、P2P 直连和代理规则属于连接与配置状态。Signal 不要求屏幕录制、麦克风、摄像头或辅助功能权限。</div>
    <div v-if="actionError" class="action-error" role="alert">{{ actionError }}</div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { QuestionFilled, Refresh } from '@element-plus/icons-vue'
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
const bridgeAuthorized = computed(() => Boolean(bridge.value?.supported && bridge.value.service_registered))
const dnsAuthorized = computed(() => Boolean(dnsStatus.value?.supported && dnsStatus.value.domain_count > 0 && dnsStatus.value.configured_domains === dnsStatus.value.domain_count))
const bridgeNeedsAuthorization = computed(() => Boolean(bridge.value?.supported && !bridgeAuthorized.value))
const dnsNeedsAuthorization = computed(() => Boolean(dnsStatus.value?.supported && dnsStatus.value.domain_count > 0 && !dnsAuthorized.value))
const authorizedCount = computed(() => Number(bridgeAuthorized.value) + Number(dnsAuthorized.value))
const allAuthorized = computed(() => authorizedCount.value === 2)
const summaryTitle = computed(() => {
  if (bridge.value && !bridge.value.supported) return '当前系统不适用 macOS 权限配置'
  if (!bridge.value || !dnsStatus.value) return '正在检测必要授权'
  if (dnsStatus.value.supported && !dnsStatus.value.domain_count) return '等待授权 Web 域名同步'
  return allAuthorized.value ? '必要授权已完成' : `还需完成 ${2 - authorizedCount.value} 项必要授权`
})
const bridgeText = computed(() => {
  if (!bridge.value) return '待检测'
  if (!bridge.value.supported) return '不适用'
  return bridgeAuthorized.value ? '已授权' : '未授权'
})
const dnsText = computed(() => {
  if (!dnsStatus.value) return '待检测'
  if (!dnsStatus.value.supported) return '不适用'
  if (!dnsStatus.value.domain_count) return '等待 Web 资源同步'
  return dnsAuthorized.value ? '已授权' : '未授权'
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
  if (!actionError.value && bridgeAuthorized.value) ElMessage.success('本机 HTTPS 辅助服务已授权')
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
  if (!actionError.value && dnsAuthorized.value) ElMessage.success('精确域名解析已授权')
}

const showOptionalHelp = () => ElMessageBox.alert('Web 访问不需要此项。仅在使用需要 127.1.x.x 本地地址的 SSH/Kubernetes 资源时，系统才可能请求管理员授权。', '其他资源本地地址', { confirmButtonText: '知道了' })
const showInstructions = () => ElMessageBox.alert('先安装完整的 Signal Desktop macOS 包，再登录并在本页逐项检测、授权。完成后到 Web 页面用原 HTTPS 域名打开资源，核对证书和 P2P／中继状态。拒绝授权可稍后重试；不要在 Signal 页面输入管理员密码，也不要忽略浏览器证书警告。', '安装与使用说明', { confirmButtonText: '知道了' })

onMounted(() => { void refresh() })
</script>

<style scoped>
.permissions-page{height:100%;min-height:0;display:flex;flex-direction:column;background:#f4f6f9;color:#262626}
.page-header{flex:none;display:flex;align-items:center;justify-content:space-between;gap:16px;background:#fff;border-bottom:1px solid #ebeef5;padding:18px 28px}
.header-left{min-width:0}.header-left h2{margin:0;color:#1f2937;font-size:19px;font-weight:600}.header-left p{margin:4px 0 0;color:#909399;font-size:12px;line-height:1.5}
.header-right{display:flex;align-items:center;gap:8px;flex:none}.permissions-content{flex:1;min-height:0;overflow-y:auto;padding:20px 28px 28px}
.summary{display:flex;align-items:center;justify-content:space-between;gap:14px;margin-bottom:18px;background:#fff;border:1px solid #e5e7eb;border-radius:8px;padding:14px 16px}
.summary strong{font-size:14px;font-weight:600}.summary small{display:block;color:#8c8c8c;font-size:12px;margin-top:2px}.count{font-size:12px;color:#d48806;white-space:nowrap}.summary.ready .count{color:#389e0d}
.section-head{display:flex;justify-content:space-between;align-items:baseline;gap:8px;margin:18px 0 8px}.section-head h2{font-size:14px;font-weight:600;margin:0}.section-head small{font-size:12px;color:#8c8c8c}
.rows{border:1px solid #e5e7eb;border-radius:8px;overflow:hidden;background:#fff}.row{display:grid;grid-template-columns:40px minmax(0,1fr) minmax(185px,220px);gap:14px;align-items:center;min-height:76px;padding:12px 16px;border-top:1px solid #f0f0f0}.row:first-child{border-top:0}
.icon{display:grid;place-items:center;background:#eaf2ff;color:#2b65ab;width:39px;height:39px;border-radius:9px;font-size:19px}
.description{min-width:0}.description strong{display:block;font-size:13px;font-weight:500}.description small{display:block;color:#8c8c8c;font-size:12px;margin-top:3px;line-height:1.45}.description .reason{color:#ad6b15}
.permission-state{display:flex;align-items:center;justify-content:flex-end;gap:12px}.permission-state :deep(.el-button){min-width:116px}.status{font-size:12px;color:#d48806;white-space:nowrap}.status.ready{color:#389e0d;font-weight:600}.status.optional{color:#8c8c8c}
.note{margin-top:14px;padding:10px 12px;background:#fafafa;border:1px solid #e8e8e8;border-radius:4px;color:#595959;font-size:12px}.action-error{margin-top:14px;color:#b42318}
@media(max-width:760px){.page-header{padding:16px}.permissions-content{padding:16px}.row{grid-template-columns:40px minmax(0,1fr);gap:8px 12px}.permission-state{grid-column:2;justify-content:flex-start;flex-wrap:wrap}.summary{align-items:flex-start;flex-wrap:wrap}.section-head{flex-wrap:wrap}}
</style>
