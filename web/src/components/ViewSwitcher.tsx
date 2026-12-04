import { Suspense, useState, type ReactNode } from 'react';

export function ViewSwitcher({ label, views }: {
  label: string;
  views: readonly [name: string, content: ReactNode][];
}) {
  const [selected, setSelected] = useState(views[0][0]);
  return (
    <div className="space-y-5">
      <div role="group" aria-label={label} className="flex flex-wrap gap-2">
        {views.map(([name]) => (
          <button key={name} type="button" aria-pressed={name === selected}
            className="rounded-lg border border-slate-700 px-3 py-2 text-sm font-medium text-slate-300 aria-pressed:border-sky-500/50 aria-pressed:bg-sky-500/15 aria-pressed:text-sky-200"
            onClick={() => setSelected(name)}>
            {name}
          </button>
        ))}
      </div>
      <Suspense fallback={<p role="status" className="text-sm text-slate-400">Loading {selected.toLowerCase()}…</p>}>
        {views.find(([name]) => name === selected)?.[1]}
      </Suspense>
    </div>
  );
}
