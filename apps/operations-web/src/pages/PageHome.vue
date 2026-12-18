<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
defineProps<{ kind: 'forbidden' | 'notFound' }>()
const route = useRoute()
const messages = {
  forbidden: ['无权访问', '当前账号没有访问该页面的角色权限。', '返回工作台'],
  notFound: ['页面不存在', '请检查地址，或返回工作台。', '返回工作台'],
}
</script>

<template>
  <main class="result panel">
    <div class="seal">!</div>
    <h1>{{ messages[kind][0] }}</h1>
    <p>{{ messages[kind][1] }}<span v-if="route.query.redirect">（{{ route.query.redirect }}）</span></p>
    <div class="row"><router-link class="btn" to="/">{{ messages[kind][2] }}</router-link></div>
  </main>
</template>
