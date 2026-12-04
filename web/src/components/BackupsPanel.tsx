import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { useRef, useState, type FormEvent } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { createBackup, downloadArchive, listBackups, restoreArchive } from '../api/client';
import { ErrorAlert, errorMessage } from './libraryUi';

const MAX_RESTORE_BYTES = 10 * 1024 * 1024;
const buttonClass =
  'rounded-lg bg-slate-700 px-3 py-2 text-sm font-medium text-white hover:bg-slate-600 disabled:opacity-50';

export function BackupsPanel() {
  const offline = useOffline();
  const client = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const snapshots = useQuery({
    queryKey: ['backups'],
    queryFn: ({ signal }) => listBackups(signal),
    retry: false,
    refetchInterval: offline ? false : 60_000,
  });
  const backup = useMutation({
    mutationFn: createBackup,
    onSuccess: () => client.invalidateQueries({ queryKey: ['backups'] }),
  });
  const download = useMutation({ mutationFn: downloadArchive });
  const restore = useMutation({
    mutationKey: ['restore-archive'],
    mutationFn: restoreArchive,
    onSuccess: async () => {
      setFile(null);
      setConfirmed(false);
      if (input.current) input.current.value = '';
      await client.cancelQueries();
      client.removeQueries({ type: 'inactive' });
      return client.invalidateQueries();
    },
  });
  const fileTooLarge = file !== null && file.size > MAX_RESTORE_BYTES;
  const busy = offline || backup.isPending || download.isPending || restore.isPending;
  const status = snapshots.data;
  const retentionLimits = status ? [
    status.retention_count ? `${status.retention_count} per backup type` : '',
    status.retention_days ? `${status.retention_days} days` : '',
  ].filter(Boolean) : [];

  function submitRestore(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (file && confirmed && !fileTooLarge && !busy) restore.mutate(file);
  }

  return (
    <section aria-labelledby="backups-title" className="space-y-6 rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
      <h2 id="backups-title" className="text-xl font-semibold text-white">Backups and restore</h2>

      {status && (
        <div className="space-y-3 text-sm text-slate-300">
          <div className="flex flex-wrap items-center gap-3">
            <span>{status.enabled ? 'Daily backups enabled' : 'Automatic backups disabled'}</span>
            {status.last_status === 'ok' && (
              <span className="rounded-full bg-emerald-950 px-2.5 py-1 font-medium text-emerald-200">Healthy</span>
            )}
            {status.last_status === 'failed' && (
              <span className="rounded-full bg-rose-950 px-2.5 py-1 font-medium text-rose-200">Backup failed</span>
            )}
          </div>
          <dl className="grid gap-3 sm:grid-cols-3">
            <div>
              <dt className="font-medium text-slate-100">Last SQLite backup</dt>
              <dd>{status.last_backup_at ? <BackupTime value={status.last_backup_at} /> : 'None yet'}</dd>
            </div>
            {status.next_backup_at && (
              <div>
                <dt className="font-medium text-slate-100">Next backup due</dt>
                <dd><BackupTime value={status.next_backup_at} /></dd>
              </div>
            )}
            <div>
              <dt className="font-medium text-slate-100">Retention</dt>
              <dd>{retentionLimits.length ? retentionLimits.join(' · ') : 'No automatic limits'}</dd>
            </div>
          </dl>
          {status.last_error && <ErrorAlert message={status.last_error} />}
        </div>
      )}

      <div className="space-y-2">
        <button type="button" className={buttonClass} disabled={busy} title={offline ? OFFLINE_MESSAGE : undefined} onClick={() => backup.mutate()}>
          {backup.isPending ? 'Creating snapshot…' : 'Create backup snapshot'}
        </button>
        {backup.isSuccess && <p role="status" className="text-sm text-emerald-200">Snapshot created. {backup.data.filename}</p>}
        {backup.isError && <ErrorAlert message={errorMessage(backup.error, 'Could not create the snapshot.')} />}
        {snapshots.isPending && <p className="text-sm text-slate-300">Loading snapshots…</p>}
        {snapshots.isError && <ErrorAlert message={errorMessage(snapshots.error, 'Could not list snapshots.')} />}
        {status?.snapshots_error && <ErrorAlert message={status.snapshots_error} />}
        {status?.snapshots.length === 0 && !status.snapshots_error && <p className="text-sm text-slate-300">No saved backups yet.</p>}
        {Boolean(snapshots.data?.snapshots.length) && (
          <ul aria-label="Recent backups" className="max-h-48 space-y-2 overflow-auto text-sm text-slate-300">
            {snapshots.data?.snapshots.map((snapshot) => (
              <li key={snapshot.filename} className="flex flex-wrap gap-x-3">
                <span className="break-all font-mono">{snapshot.filename}</span>
                <span>{snapshot.kind === 'json' ? 'JSON archive' : 'SQLite snapshot'}</span>
                <BackupTime value={snapshot.created_at} />
                <span>{snapshot.size_bytes.toLocaleString()} bytes</span>
              </li>
            ))}
          </ul>
        )}
      </div>

      <div className="space-y-2 border-t border-slate-800 pt-5">
        <button type="button" className={buttonClass} disabled={busy} title={offline ? OFFLINE_MESSAGE : undefined} onClick={() => download.mutate()}>
          {download.isPending ? 'Preparing export…' : 'Download lossless JSON export'}
        </button>
        <p className="text-sm text-slate-300">Includes household data. Profile PINs and sessions are excluded.</p>
        {download.isSuccess && <p role="status" className="text-sm text-emerald-200">JSON export download started.</p>}
        {download.isError && <ErrorAlert message={errorMessage(download.error, 'Could not download the archive.')} />}
      </div>

      <form onSubmit={submitRestore} className="space-y-3 border-t border-slate-800 pt-5">
        <h3 className="font-semibold text-white">Restore a JSON archive</h3>
        <p className="text-sm text-slate-300">Restore replaces household data after creating a SQLite snapshot. Unlock all PIN-protected profiles before continuing.</p>
        <label className="block space-y-1 text-sm text-slate-200">
          <span>Restore archive (max 10 MiB)</span>
          <input
            ref={input}
            type="file"
            accept=".json,application/json"
            disabled={busy}
            onChange={(event) => {
              setFile(event.target.files?.[0] ?? null);
              setConfirmed(false);
              restore.reset();
            }}
            className="block max-w-full rounded-lg border border-slate-700 bg-slate-950 p-1.5 file:mr-3 file:rounded file:border-0 file:bg-slate-700 file:px-3 file:py-1 file:text-white"
          />
        </label>
        <label className="flex items-start gap-2 text-sm text-slate-200">
          <input type="checkbox" checked={confirmed} disabled={!file || fileTooLarge || busy} onChange={(event) => setConfirmed(event.target.checked)} />
          I confirm that this archive will replace the current household data.
        </label>
        <button type="submit" className={buttonClass} disabled={!file || !confirmed || fileTooLarge || busy} title={offline ? OFFLINE_MESSAGE : undefined}>
          {restore.isPending ? 'Restoring archive…' : 'Restore household data'}
        </button>
        {fileTooLarge && <ErrorAlert message="The restore archive exceeds 10 MiB." />}
        {restore.isError && <ErrorAlert message={errorMessage(restore.error, 'Could not restore the archive.')} />}
        {restore.isSuccess && (
          <p role="status" className="text-sm text-emerald-200">
            Household data restored. Pre-restore snapshot {restore.data.pre_restore_backup.filename}.
          </p>
        )}
      </form>
    </section>
  );
}

function BackupTime({ value }: { value: string }) {
  return <time dateTime={value}>{new Date(value).toLocaleString()}</time>;
}
