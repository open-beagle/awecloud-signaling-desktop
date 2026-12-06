<template>
  <div class="resource-page">
    <div class="page-header">
      <div>
        <h1>Web</h1>
        <p>当前账号可加速访问的 Web 应用，支持一键打开并自动走 P2P 通道</p>
      </div>
      <div class="manual-actions">
        <span v-if="domainsStore.lastFetchedAt" class="fetched-at">上次获取：{{ domainsStore.lastFetchedAt }}</span>
        <button class="icon-btn" title="刷新并同步 Web 列表" :disabled="domainsStore.loading" @click="refreshDomains">
          <el-icon :class="{ 'is-loading': domainsStore.loading }"><Refresh /></el-icon>
        </button>
      </div>
    </div>

    <div class="toolbar">
      <el-input v-model="searchQuery" clearable placeholder="搜索应用名、域名或加速地址" class="search-input" />
      <span class="count">{{ filteredDomains.length }} / {{ webDomains.length }} 个应用</span>
    </div>

    <el-table :data="filteredDomains" stripe height="100%" empty-text="暂无可访问的 Web 应用">
      <el-table-column label="应用" min-width="260">
        <template #default="{ row }">
          <div class="primary">{{ appTitle(row) }}</div>
          <div class="secondary">{{ appUrl(row) }}</div>
        </template>
      </el-table-column>
      <el-table-column label="本地加速" min-width="150">
        <template #default="{ row }">
          <span v-if="row.resource_id" class="vip-chip">{{ row.resource_id }}:443</span>
          <span v-else class="secondary">待同步</span>
        </template>
      </el-table-column>
      <el-table-column label="通道模式" min-width="150">
        <template #default="{ row }">
          <span v-if="row.region === 'direct'" class="link-badge direct">P2P 直连</span>
          <span v-else-if="row.region && row.region.startsWith('relay:')" class="link-badge relay">中继 · {{ row.region.slice(6) }}</span>
          <el-tooltip v-else content="首次访问后将自动建立 P2P 直连或就近中继" placement="top">
            <span class="link-badge standby">待建立</span>
          </el-tooltip>
        </template>
      </el-table-column>
      <el-table-column label="状态" width="110">
        <template #default="{ row }">
          <span class="status"><i :class="row.status === 'offline' ? 'offline' : 'online'"></i>{{ row.status === 'offline' ? '离线' : '可用' }}</span>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="116" fixed="right" align="center">
        <template #default="{ row }">
          <div class="action-group">
            <el-tooltip content="在浏览器中打开" placement="top">
              <button
                class="icon-btn table-action"
                type="button"
                aria-label="在浏览器中打开"
                @click="openApp(row)"
              >
                <el-icon><TopRight /></el-icon>
              </button>
            </el-tooltip>
            <el-tooltip content="复制访问地址" placement="top">
              <button
                class="icon-btn table-action"
                type="button"
                aria-label="复制访问地址"
                @click="copyUrl(row)"
              >
                <el-icon><CopyDocument /></el-icon>
              </button>
            </el-tooltip>
          </div>
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Refresh, TopRight } from '@element-plus/icons-vue'
import { useDomainsStore } from '../stores/domains'
import type { DomainItem } from '../stores/domains'
import { OpenBrowser } from '../../bindings/github.com/open-beagle/awecloud-signaling-desktop/internal/app/app'

const domainsStore = useDomainsStore()
const webDomains = computed(() => domainsStore.webDomains)
const searchQuery = ref('')

async function refreshDomains() {
  try {
    await domainsStore.refreshDomains()
  } catch (cause: any) {
    ElMessage.error(cause?.message || 'Web 列表更新失败')
  }
}

function appTitle(domain: DomainItem) {
  if (domain.display_name) return domain.display_name
  const idx = domain.domain.indexOf('.')
  return idx > 0 ? domain.domain.slice(0, idx) : domain.domain
}

function appUrl(domain: DomainItem) {
  return `https://${domain.domain}/`
}

const filteredDomains = computed(() => {
  const query = searchQuery.value.trim().toLowerCase()
  if (!query) return webDomains.value
  return webDomains.value.filter(domain =>
    [domain.domain, appTitle(domain), domain.resource_id, domain.region]
      .some(value => value?.toLowerCase().includes(query))
  )
})

async function openApp(domain: DomainItem) {
  const url = appUrl(domain)
  try {
    await OpenBrowser(url)
  } catch (cause: any) {
    ElMessage.error(cause?.message || `无法打开 ${url}`)
  }
}

async function copyUrl(domain: DomainItem) {
  const url = appUrl(domain)
  try {
    await navigator.clipboard.writeText(url)
    ElMessage.success(`已复制：${url}`)
  } catch (cause: any) {
    ElMessage.error(cause?.message || '复制失败')
  }
}
</script>

<style scoped src="../styles/resource-list.css"></style>
<style scoped>
.vip-chip {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
  color: #409eff;
  background: #ecf5ff;
  border: 1px solid #d9ecff;
  border-radius: 4px;
  padding: 2px 7px;
}

.action-group {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.link-badge {
  display: inline-flex;
  align-items: center;
  font-size: 12px;
  font-weight: 500;
  border-radius: 4px;
  padding: 2px 8px;
  line-height: 1.5;
}

.link-badge.direct {
  color: #1f7a3e;
  background: #edf9f0;
  border: 1px solid #bce8c9;
}

.link-badge.relay {
  color: #9a5b13;
  background: #fff7e6;
  border: 1px solid #f5d393;
}

.link-badge.standby {
  color: #606266;
  background: #f4f4f5;
  border: 1px solid #e4e7ed;
}
</style>
