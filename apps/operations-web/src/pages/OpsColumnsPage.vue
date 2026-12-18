<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { EmptyState, ErrorNotice, LoadingState } from '@my-market/web-ui'
import { api } from '../api'

interface ColumnView {
  columnId: number
  name: string
  slug: string
  description: string
  position: number
  status: string
  version: number
  productIds: number[]
}

const columns = ref<ColumnView[]>([])
const loading = ref(false)
const error = ref<unknown>(null)
const form = ref({ name: '', slug: '', description: '', position: 0, status: 'DRAFT' })
const assignForm = ref<Record<number, { productId: string; position: number }>>({})
const editForm = ref<Record<number, { name: string; slug: string; description: string; position: number }>>({})

async function load() {
  loading.value = true
  error.value = null
  try {
    columns.value = (await api.contentAdminColumns()) as unknown as ColumnView[]
    for (const column of columns.value) {
      editForm.value[column.columnId] = {
        name: column.name,
        slug: column.slug,
        description: column.description,
        position: column.position,
      }
      if (!assignForm.value[column.columnId]) {
        assignForm.value[column.columnId] = { productId: '', position: column.productIds.length }
      }
    }
  } catch (caught) {
    error.value = caught
  } finally {
    loading.value = false
  }
}

async function create() {
  error.value = null
  try {
    await api.createContentColumn({ ...form.value, position: Number(form.value.position) })
    form.value = { name: '', slug: '', description: '', position: 0, status: 'DRAFT' }
    await load()
  } catch (caught) {
    error.value = caught
  }
}

async function save(column: ColumnView) {
  error.value = null
  try {
    const edit = editForm.value[column.columnId]
    await api.updateContentColumn(column.columnId, {
      ...edit,
      position: Number(edit.position),
      expectedVersion: column.version,
    })
    await load()
  } catch (caught) {
    error.value = caught
  }
}

async function changeStatus(column: ColumnView, status: string) {
  error.value = null
  try {
    await api.changeContentColumnStatus(column.columnId, { status, expectedVersion: column.version })
    await load()
  } catch (caught) {
    error.value = caught
  }
}

async function assign(column: ColumnView) {
  const input = assignForm.value[column.columnId]
  if (!input || !input.productId.trim()) return
  error.value = null
  try {
    await api.assignContentProduct(column.columnId, {
      productId: Number(input.productId),
      position: Number(input.position),
    })
    input.productId = ''
    await load()
  } catch (caught) {
    error.value = caught
  }
}

async function removeProduct(column: ColumnView, productId: number) {
  error.value = null
  try {
    await api.removeContentProduct(column.columnId, productId)
    await load()
  } catch (caught) {
    error.value = caught
  }
}

onMounted(load)
</script>

<template>
  <div class="stack">
    <div class="row between">
      <div>
        <h1>栏目编排</h1>
        <small class="muted">管理买家首页栏目、商品顺序与发布状态。</small>
      </div>
      <button class="btn ghost" type="button" :disabled="loading" @click="load">刷新</button>
    </div>
    <ErrorNotice :error="error" />

    <section class="card">
      <h2>新建栏目</h2>
      <form class="row" @submit.prevent="create">
        <input v-model="form.name" class="input" placeholder="栏目名称" required />
        <input v-model="form.slug" class="input" placeholder="英文标识，如 home-featured" required />
        <input v-model="form.description" class="input" placeholder="栏目说明" />
        <input v-model.number="form.position" class="input" type="number" placeholder="排序" style="width: 90px" />
        <select v-model="form.status" aria-label="状态">
          <option value="DRAFT">草稿</option>
          <option value="PUBLISHED">发布</option>
          <option value="HIDDEN">隐藏</option>
        </select>
        <button class="btn" type="submit">创建</button>
      </form>
    </section>

    <LoadingState v-if="loading" />
    <EmptyState v-else-if="!columns.length" title="还没有栏目" hint="创建一个首页栏目并添加商品。" />
    <section v-for="column in columns" v-else :key="column.columnId" class="card">
      <div class="row between">
        <div>
          <h2>{{ column.name }} <small class="muted">{{ column.status }}</small></h2>
          <small class="muted">{{ column.slug }} · 排序 {{ column.position }} · v{{ column.version }}</small>
        </div>
        <div class="row">
          <button v-if="column.status !== 'PUBLISHED'" class="btn" type="button" @click="changeStatus(column, 'PUBLISHED')">发布</button>
          <button v-if="column.status === 'PUBLISHED'" class="btn ghost" type="button" @click="changeStatus(column, 'HIDDEN')">隐藏</button>
          <button v-if="column.status !== 'DRAFT'" class="btn ghost" type="button" @click="changeStatus(column, 'DRAFT')">转为草稿</button>
        </div>
      </div>
      <form class="row" @submit.prevent="save(column)">
        <input v-model="editForm[column.columnId].name" class="input" placeholder="名称" />
        <input v-model="editForm[column.columnId].slug" class="input" placeholder="英文标识" />
        <input v-model="editForm[column.columnId].description" class="input" placeholder="说明" />
        <input v-model.number="editForm[column.columnId].position" class="input" type="number" style="width: 90px" />
        <button class="btn ghost" type="submit">保存</button>
      </form>
      <h3>商品（{{ column.productIds.length }}）</h3>
      <div class="row">
        <span v-for="productId in column.productIds" :key="productId" class="tag">
          #{{ productId }}
          <button class="link" type="button" @click="removeProduct(column, productId)">移除</button>
        </span>
        <small v-if="!column.productIds.length" class="muted">尚未添加商品</small>
      </div>
      <form class="row" @submit.prevent="assign(column)">
        <input v-model="assignForm[column.columnId].productId" class="input" placeholder="商品 ID" style="width: 120px" />
        <input v-model.number="assignForm[column.columnId].position" class="input" type="number" placeholder="排序" style="width: 90px" />
        <button class="btn ghost" type="submit">添加商品</button>
      </form>
    </section>
  </div>
</template>
