<script lang="ts">
  /**
   * A page's head. On a desktop it is vibekit's PageHead, whose title is the page's one h1 (the
   * masthead's title is a plain line). On a phone the shell's PhoneHeader carries the page's
   * title as its h1, so this keeps the rest of the head (eyebrow, lede, byline, actions) and no
   * second heading: one h1 per page, the ownHeading split SuperPipeline's shell makes.
   */
  import { PageHead, usePhone, type PageHeadProps } from '@superjackfruitlabs/vibekit-ui';
  import { PHONE_QUERY } from '../lib/phone';

  let { eyebrow, title, lede, byline, actions, crumbs }: PageHeadProps = $props();
  const phone = usePhone(PHONE_QUERY);
</script>

{#if phone.current}
  <div class="sb-phonehead">
    {#if eyebrow}<p class="sb-meta sb-tight">{eyebrow}</p>{/if}
    {#if lede}<p class="sb-tight">{#if typeof lede === 'string'}{lede}{:else}{@render lede()}{/if}</p>{/if}
    {#if byline || actions}<div class="sb-phonehead__row">{#if byline}{@render byline()}{/if}{#if actions}{@render actions()}{/if}</div>{/if}
  </div>
{:else}
  <PageHead {eyebrow} {title} {lede} {byline} {actions} {crumbs} />
{/if}
