<script setup lang="ts">
// 账号标签：MySQL 用专门页面（DbUsersTab：/users、/users/sql），其他有账号能力的驱动用通用页面（GenericAccounts：/accounts）。
// 连接还没取到时交给专门页面显示加载中与「连接不存在」。
import { computed } from 'vue'
import type { Tab } from '@/modules/registry'
import DbUsersTab from './DbUsersTab.vue'
import GenericAccounts from './GenericAccounts.vue'
import { useConns } from '@/stores/conns'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const conn = computed(() => conns.byId[props.tab.params.connectionId])
</script>

<template>
  <DbUsersTab v-if="!conn || conn.driver === 'mysql'" :tab="tab" :active="active" />
  <GenericAccounts v-else :tab="tab" :active="active" />
</template>
