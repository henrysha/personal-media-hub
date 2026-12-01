import { ApiError, type LibraryItem } from '../api/client';

export const STATUS_LABELS: Record<string, string> = {
  none: 'Untracked',
  want_to_watch: 'Want to Watch',
  watching: 'Watching',
  caught_up: 'Caught Up',
  completed: 'Completed',
  paused: 'Paused',
  dropped: 'Dropped',
};

const STATUS_TONES: Record<string, string> = {
  none: 'border-slate-700 bg-slate-800/60 text-slate-300',
  want_to_watch: 'border-sky-500/40 bg-sky-500/10 text-sky-200',
  watching: 'border-emerald-500/40 bg-emerald-500/10 text-emerald-200',
  caught_up: 'border-teal-500/40 bg-teal-500/10 text-teal-200',
  completed: 'border-violet-500/40 bg-violet-500/10 text-violet-200',
  paused: 'border-amber-500/40 bg-amber-500/10 text-amber-200',
  dropped: 'border-rose-500/40 bg-rose-500/10 text-rose-200',
};

export function StatusBadge({ status }: { status: string }) {
  return (
    <span
      data-testid="status-badge"
      className={`inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-medium ${STATUS_TONES[status] ?? STATUS_TONES.none}`}
    >
      {STATUS_LABELS[status] ?? status}
    </span>
  );
}

export function formatEpisodeCode(season: number, episode: number): string {
  return `S${String(season).padStart(2, '0')}E${String(episode).padStart(2, '0')}`;
}

export function progressSummary(item: LibraryItem): string {
  if (item.type === 'movie') {
    return item.progress.movie_watched ? 'Watched' : 'Not watched yet';
  }
  if (!item.episodes_hydrated) {
    return 'Episode details pending';
  }
  return `${item.progress.watched_episodes} / ${item.progress.released_episodes} released episodes watched`;
}

export function Poster({ url, title }: { url?: string; title: string }) {
  if (url) {
    return (
      <img
        src={url}
        alt={`${title} poster`}
        className="h-36 w-24 shrink-0 rounded-lg border border-slate-800 bg-slate-950 object-cover"
      />
    );
  }
  return (
    <div className="flex h-36 w-24 shrink-0 items-center justify-center rounded-lg border border-slate-800 bg-slate-950 text-center text-[10px] text-slate-500">
      No poster
    </div>
  );
}

export function ErrorAlert({ message }: { message: string }) {
  return (
    <div
      role="alert"
      className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-sm text-rose-200"
    >
      {message}
    </div>
  );
}

export function errorMessage(err: unknown, fallback: string): string {
  return err instanceof ApiError ? err.detail : fallback;
}
