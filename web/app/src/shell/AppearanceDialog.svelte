<script lang="ts">
  /**
   * Appearance: vibekit's sectioned Dialog around its AppearancePicker, as SuperPipeline's
   * AppearanceDialog. Every change applies and is saved at once (in this browser's
   * localStorage); Done closes.
   */
  import { AppearancePicker, Button, Dialog, type Appearance, type Phase, type Vibe } from '@superjackfruitlabs/vibekit-ui';
  import type { Snippet } from 'svelte';
  import { PRODUCT } from '../lib/appearance';
  import BrandMark from './BrandMark.svelte';

  let { open = $bindable(false), value, phase, onchange }: { open?: boolean; value: Appearance; phase: Phase; onchange: (next: Appearance) => void } = $props();

  const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  /** What a vibe changes in SuperBench. */
  const vibeNotes: Record<Vibe, Snippet> = { daylight: nDaylight, paper: nPaper, studio: nStudio, quiet: nQuiet, console: nConsole };
  const close = () => (open = false);
</script>

{#snippet nDaylight()}Playful and sunlit, with the sky of the hour over the masthead.{/snippet}
{#snippet nPaper()}Calm and editorial: a nameplate and a section bar.{/snippet}
{#snippet nStudio()}An annual report: warm paper, ink and one colour.{/snippet}
{#snippet nQuiet()}Plain and focused: ruled rows, no decoration.{/snippet}
{#snippet nConsole()}Dense and monospaced, for the long day. The keys in the footer.{/snippet}
{#snippet vibeHint()}A vibe changes <strong>the frame, the type and the colours</strong>. Every page keeps its layout, its words and its commands in every vibe.{/snippet}
{#snippet mark()}<BrandMark class="ap-mark" />{/snippet}

<Dialog bind:open title="Appearance" description="Vibe, light or dark and time of day apply to every product on this device. The accent belongs to SuperBench alone."
  width="1000px" frame="sectioned" close="Close appearance" class="ap" onclose={close}>
  <div class="ap-content">
    <AppearancePicker product={PRODUCT} {value} {onchange} {phase} {timeZone} {vibeNotes} intro={false} {vibeHint}
      preview={{ nav: ['Benches', 'Held', 'Archived'], tabs: ['Changes', 'Timeline', 'Files'], mark }} />
  </div>
  {#snippet lead()}<span class="ap-saved">Every change applies at once and is saved in this browser.</span>{/snippet}
  {#snippet actions()}<Button onclick={close}>Done</Button>{/snippet}
</Dialog>
