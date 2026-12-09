<script setup lang="ts">
import { ref, onMounted } from 'vue'

const artwork = ref<HTMLCanvasElement>()
onMounted(() => {
  const ctx = artwork.value?.getContext('2d')
  if (!ctx) return
  ctx.scale(2, 2)
  ctx.lineCap = 'round'
  // Parallel paths fold into a hook; the lighting follows the bend.
  for (let i = 0; i < 43; i++) {
    const offset = i * 2.9
    const gradient = ctx.createLinearGradient(80, 50, 510, 460)
    gradient.addColorStop(0, '#5798ad')
    gradient.addColorStop(0.42, '#a9e9d5')
    gradient.addColorStop(0.64, '#d3f89a')
    gradient.addColorStop(1, '#468e8f')
    ctx.strokeStyle = gradient
    ctx.lineWidth = 1.45
    ctx.beginPath()
    ctx.moveTo(-100, 190 + offset)
    ctx.lineTo(130, 56 + offset)
    ctx.bezierCurveTo(200, 16 + offset, 242, 35 + offset, 303, 70 + offset)
    ctx.lineTo(448, 154 + offset)
    ctx.bezierCurveTo(524, 198 + offset, 519, 240 + offset, 450, 280 + offset)
    ctx.lineTo(307 - i * 1.1, 363 + offset + i * 0.6)
    ctx.bezierCurveTo(245 - i, 399 + offset, 205 - i, 370 + offset, 153 - i, 340 + offset)
    ctx.lineTo(49 - i, 280 + offset)
    ctx.stroke()
  }
})
</script>

<template>
  <aside class="brand" aria-label="Hooklane">
    <div class="wordmark"><i class="mark" aria-hidden="true"></i>Hooklane</div>
    <canvas ref="artwork" width="1200" height="1040" aria-hidden="true"></canvas>
  </aside>
</template>
