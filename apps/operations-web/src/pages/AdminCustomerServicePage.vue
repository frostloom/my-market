<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ErrorNotice, LoadingState, StatusBadge } from '@my-market/web-ui'
import { api } from '../api'

const loading = ref(true)
const busy = ref(false)
const error = ref<unknown>(null)
const message = ref('')
const revision = ref(0)
const configured = ref(false)
const encryptionReady = ref(true)
const llmKeyConfigured = ref(false)
const jevKeyConfigured = ref(false)
const updatedAt = ref('')
const form = ref({
  llm_base_url: '',
  llm_model: '',
  llm_protocol: 'openai',
  llm_max_output_tokens: 1024,
  llm_api_key: '',
  jev_enabled: false,
  jev_endpoint: '',
  jev_model: '',
  jev_api_key: '',
})

async function load() {
  loading.value = true
  error.value = null
  try {
    const view = (await api.adminGet('/customer-service')) as Record<string, any>
    const llm = (view.llm ?? {}) as Record<string, any>
    const jev = (view.jev ?? {}) as Record<string, any>
    revision.value = Number(view.revision ?? 0)
    configured.value = Boolean(view.configured)
    encryptionReady.value = view.encryption_ready !== false
    updatedAt.value = String(view.updated_at ?? '')
    llmKeyConfigured.value = Boolean(llm.api_key_configured)
    jevKeyConfigured.value = Boolean(jev.api_key_configured)
    form.value = {
      llm_base_url: String(llm.base_url ?? ''),
      llm_model: String(llm.model ?? ''),
      llm_protocol: String(llm.protocol || 'openai'),
      llm_max_output_tokens: Number(llm.max_output_tokens ?? 1024),
      llm_api_key: '',
      jev_enabled: Boolean(jev.enabled),
      jev_endpoint: String(jev.endpoint ?? ''),
      jev_model: String(jev.model ?? ''),
      jev_api_key: '',
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}
async function save() {
  busy.value = true
  error.value = null
  message.value = ''
  try {
    const saved = (await api.adminPost('/customer-service', {
      revision: revision.value,
      llm: {
        base_url: form.value.llm_base_url.trim(),
        model: form.value.llm_model.trim(),
        protocol: form.value.llm_protocol,
        max_output_tokens: Number(form.value.llm_max_output_tokens),
        api_key: form.value.llm_api_key,
      },
      jev: {
        enabled: form.value.jev_enabled,
        endpoint: form.value.jev_endpoint.trim(),
        model: form.value.jev_model.trim(),
        api_key: form.value.jev_api_key,
      },
    })) as Record<string, any>
    revision.value = Number(saved.revision ?? revision.value + 1)
    configured.value = Boolean(saved.configured)
    encryptionReady.value = saved.encryption_ready !== false
    updatedAt.value = String(saved.updated_at ?? '')
    llmKeyConfigured.value = Boolean(saved.llm?.api_key_configured)
    jevKeyConfigured.value = Boolean(saved.jev?.api_key_configured)
    form.value.llm_api_key = ''
    form.value.jev_api_key = ''
    message.value = '客服配置已保存并生效'
  } catch (caught) {
    error.value = caught
  } finally {
    busy.value = false
  }
}
onMounted(load)
</script>

<template>
  <div class="heading">
    <div><div class="cap">AI 管理</div><h1>AI 客服配置</h1></div>
    <button class="btn ghost" :disabled="loading" @click="load">刷新</button>
  </div>
  <ErrorNotice :error="error" />
  <p v-if="message" class="note">{{ message }}</p>
  <LoadingState v-if="loading" />
  <template v-else>
    <section class="panel">
      <div class="row between">
        <h3>生效状态</h3>
        <StatusBadge :status="configured ? 'ACTIVE' : 'DEFAULT'" :label="configured ? '已发布配置' : '环境默认配置'" />
      </div>
      <p class="mt">配置版本：{{ revision }} · 更新时间：{{ updatedAt || '-' }}</p>
      <p v-if="!encryptionReady" class="note warn">服务端尚未配置密钥加密主密钥，保存前需要先完成加密配置。</p>
    </section>
    <section class="panel">
      <h3>客服 LLM</h3>
      <div class="field-row mt">
        <label class="field"><span>上游地址</span><input v-model="form.llm_base_url" class="input" placeholder="https://api.example.com/v1" /></label>
        <label class="field"><span>模型</span><input v-model="form.llm_model" class="input" /></label>
        <label class="field">
          <span>协议</span>
          <select v-model="form.llm_protocol">
            <option value="openai">openai</option>
            <option value="anthropic">anthropic</option>
          </select>
        </label>
        <label class="field"><span>最大输出 token</span><input v-model.number="form.llm_max_output_tokens" class="input" type="number" min="1" max="65536" /></label>
        <label class="field">
          <span>LLM 密钥（{{ llmKeyConfigured ? '已配置，留空沿用' : '未配置' }}）</span>
          <input v-model="form.llm_api_key" class="input" type="password" autocomplete="off" />
        </label>
      </div>
    </section>
    <section class="panel">
      <h3>JEV 安全校验</h3>
      <div class="field-row mt">
        <label class="row"><input v-model="form.jev_enabled" type="checkbox" /><span>启用 JEV</span></label>
        <label class="field"><span>JEV 地址</span><input v-model="form.jev_endpoint" class="input" placeholder="https://jev.example.com/v1" /></label>
        <label class="field"><span>JEV 模型</span><input v-model="form.jev_model" class="input" /></label>
        <label class="field">
          <span>JEV 密钥（{{ jevKeyConfigured ? '已配置，留空沿用' : '未配置' }}）</span>
          <input v-model="form.jev_api_key" class="input" type="password" autocomplete="off" />
        </label>
      </div>
    </section>
    <div class="row">
      <button class="btn" type="button" :disabled="busy || !encryptionReady" @click="save">{{ busy ? '保存中…' : '保存并发布配置' }}</button>
    </div>
  </template>
</template>
