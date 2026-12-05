<script lang="ts">
  /**
   * The SuperBench mark: the translucent-v2 continuous fold, in the pack's compact one-colour
   * form (mark-current.svg), inlined so it takes its colour from CSS (shell.css `.brandmark`):
   * the brand sea-green on a light ground, white on a dark one. The geometry is the pack's.
   * Decorative beside the name, so hidden from assistive technology.
   */
  let { class: className = '' }: { class?: string } = $props();
</script>

<svg class="brandmark {className}" viewBox="0 0 256 256" aria-hidden="true" focusable="false">
  <path d="M123.25 125.34L123.25 64.50L193.60 111.75L193.60 172.59Z" fill="currentColor" />
  <path d="M31.00 177.00L31.00 99.00L101.35 146.25L101.35 224.25Z" fill="currentColor" />
  <path d="M0 0H145V93Q145 100 138 100H130Q123 100 123 93V30Q123 22 115 22H30Q22 22 22 30V93Q22 100 15 100H7Q0 100 0 93Z" transform="matrix(.75 -.42 0 .78 101.35 146.25)" fill="currentColor" />
  <path d="M31.00 99.00L139.75 38.10L210.10 85.35L101.35 146.25Z" fill="currentColor" />
</svg>
