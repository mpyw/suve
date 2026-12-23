<script lang="ts">
  import type { Snippet } from 'svelte';

  interface Props {
    testid: string;
    ondismiss: () => void;
    children: Snippet;
  }

  let { testid, ondismiss, children }: Props = $props();
</script>

<div class="notice" role="status" data-testid={testid}>
  <div class="notice-body">{@render children()}</div>
  <button type="button" class="notice-dismiss" aria-label="Dismiss" onclick={ondismiss}>×</button>
</div>

<style>
  .notice {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    margin: 12px 16px 0;
    padding: 12px 14px;
    background: rgba(255, 152, 0, 0.12);
    border: 1px solid #ff9800;
    border-radius: 6px;
    color: #ffb74d;
    font-size: 13px;
  }

  .notice-body {
    flex: 1;
  }

  .notice-dismiss {
    background: none;
    border: none;
    color: #ffb74d;
    font-size: 18px;
    line-height: 1;
    cursor: pointer;
    padding: 0 4px;
  }

  .notice-dismiss:hover {
    color: #fff;
  }
</style>
