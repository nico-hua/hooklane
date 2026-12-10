<script setup lang="ts">
const paths = {
  'arrow-left': 'M20 12H4 M11 5l-7 7 7 7',
  building: 'M4 21V5l11-2v18 M15 9h5v12 M2 21h20 M8 8h1 M8 12h1 M8 16h1 M12 7h.1 M12 11h.1 M12 15h.1',
  users: 'M16 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2 M14 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0 M17 4a4 4 0 0 1 0 7 M20 20v-2a4 4 0 0 0-3-4',
  refresh: 'M20 5v5h-5 M4 19v-5h5 M5 9a8 8 0 0 1 13-4l2 3 M4 16l2 3a8 8 0 0 0 13-4',
  'user-plus': 'M14 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0 M2 21v-2a5 5 0 0 1 5-5h5a5 5 0 0 1 5 5v2 M19 6v6 M16 9h6',
  copy: 'M9 9h11v12H9z M15 6V3H3v13h3',
  'log-out': 'M10 4H4v16h6 M9 12h12 M16 7l5 5-5 5',
  mail: 'M3 5h18v14H3z M3 6l9 7 9-7',
  bell: 'M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9 M10 20a2.4 2.4 0 0 0 4 0',
  x: 'M6 6l12 12 M18 6 6 18',
  check: 'M4 12l5 5L20 6',
  alert: 'M12 3 2 21h20z M12 9v5 M12 17v.1',
  info: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0z M12 11v6 M12 7v.1',
  trash: 'M3 6h18 M9 6V3h6v3 M6 6l1 15h10l1-15 M10 10v7 M14 10v7',
  plus: 'M12 5v14 M5 12h14',
  key: 'M14 4a5 5 0 0 1 6 7 5 5 0 0 1-7 2l-6 7H3v-4l7-6a5 5 0 0 1 4-6z M16 7h.1',
  calendar: 'M3 5h18v16H3z M3 10h18 M7 3v4 M17 3v4',
} as const

defineProps<{ name: keyof typeof paths }>()
</script>

<template>
  <svg class="ui-icon" width="18" height="18" viewBox="0 0 24 24" fill="none"
    stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"
    aria-hidden="true" focusable="false">
    <path :d="paths[name]" />
  </svg>
</template>
