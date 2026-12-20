import { usePwaUpdate } from '../hooks/usePwaUpdate';

export function PwaUpdateBanner() {
  const { updateReady, reload, dismiss, error } = usePwaUpdate();
  if (!updateReady) return null;

  return (
    <div
      role="status"
      aria-live="polite"
      className="fixed inset-x-0 bottom-0 z-50 flex justify-center px-4 pb-[max(1rem,env(safe-area-inset-bottom))] pl-[max(1rem,env(safe-area-inset-left))] pr-[max(1rem,env(safe-area-inset-right))]"
    >
      <div className="flex w-full max-w-md items-center justify-between gap-3 rounded-xl border border-sky-500/40 bg-slate-900 px-4 py-3 text-sm text-slate-100 shadow-lg">
        <span>
          Update available
          {error && <span className="mt-1 block text-xs text-amber-200">{error}</span>}
        </span>
        <span className="flex gap-2">
          <button
            type="button"
            onClick={reload}
            className="rounded-lg bg-sky-500 px-3 py-1.5 font-medium text-slate-950 hover:bg-sky-400"
          >
            Reload
          </button>
          <button
            type="button"
            onClick={dismiss}
            className="rounded-lg px-3 py-1.5 font-medium text-slate-300 hover:bg-slate-800"
          >
            Dismiss
          </button>
        </span>
      </div>
    </div>
  );
}
