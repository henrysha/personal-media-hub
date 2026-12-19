import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken } from './api/client';
import { setHostUnavailable } from './offline/connection';
import { createAppRouter } from './router';

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderApp(initialPath: string) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createAppRouter(history);

  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

const baseSession = {
  authenticated: true,
  active_profile_id: 'prof-1',
  unlocked_profile_ids: ['prof-1'],
  csrf_token: 'csrf-imports-token',
  expires_at: '2027-01-01T00:00:00Z',
};

const baseProfiles = [
  {
    id: 'prof-1',
    name: 'Alex',
    kind: 'individual',
    has_pin: false,
    is_locked: false,
    member_profile_ids: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  },
];

describe('ImportsPage (Settings & Imports)', () => {
  afterEach(() => {
    cleanup();
    clearCSRFToken();
    setHostUnavailable(false);
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('creates and lists a snapshot, downloads the JSON, and requires confirmation before restoring raw archive bytes', async () => {
    const filename = 'mediahub-export-20260101T120000Z.json';
    const manual = {
      filename: 'snapshot-test.sqlite',
      created_at: '2026-01-01T12:00:00Z',
      size_bytes: 4096,
      kind: 'sqlite',
      sha256: 'abc',
    };
    const beforeRestore = { ...manual, filename: 'pre-restore-test.sqlite' };
    const savedExport = { ...manual, filename: 'export-test.json', kind: 'json' };
    const archive = '{"schema_version":1,"tables":{"prices":[9007199254740993]}}';
    const file = new File([archive], filename, { type: 'application/json' });
    const createObjectURL = vi.fn(() => 'blob:household-export');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', class extends URL {
      static createObjectURL = createObjectURL;
      static revokeObjectURL = revokeObjectURL;
    });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      expect(this.download).toBe(filename);
      expect(this.href).toBe('blob:household-export');
    });
    let restoreCalls = 0;
    let snapshots = [manual, savedExport];
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init) => {
      const headers = new Headers(init?.headers);
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (String(url).startsWith('/api/imports?')) return jsonResponse({ jobs: [] });
      if (url === '/api/backups' && init?.method === 'POST') {
        expect(headers.get('X-CSRF-Token')).toBe(baseSession.csrf_token);
        return jsonResponse(manual, 201);
      }
      if (url === '/api/backups') return jsonResponse({
        snapshots, enabled: true, last_status: 'ok', last_backup_at: manual.created_at,
        next_backup_at: '2026-01-02T12:00:00Z', retention_count: 30, retention_days: 14,
      });
      if (url === '/api/export') {
        return new Response(archive, {
          headers: { 'Content-Disposition': `attachment; filename="${filename}"` },
        });
      }
      if (url === '/api/restore' && init?.method === 'POST') {
        restoreCalls++;
        expect(headers.get('X-CSRF-Token')).toBe(baseSession.csrf_token);
        expect(headers.get('Content-Type')).toBe('application/json');
        expect(init.body).toBe(file);
        snapshots = [beforeRestore, manual, savedExport];
        return jsonResponse({ pre_restore_backup: beforeRestore });
      }
      return jsonResponse({ detail: 'Unexpected request' }, 404);
    });

    renderApp('/settings');
    await screen.findByRole('list', { name: 'Recent backups' });
    expect(screen.getByText('Daily backups enabled')).toBeInTheDocument();
    expect(screen.getByText('Healthy')).toBeInTheDocument();
    expect(screen.getByText('Last SQLite backup').nextElementSibling?.querySelector('time')).toHaveAttribute('datetime', manual.created_at);
    expect(screen.getByText('Next backup due').nextElementSibling?.querySelector('time')).toHaveAttribute('datetime', '2026-01-02T12:00:00Z');
    expect(screen.getByText('30 per backup type · 14 days')).toBeInTheDocument();
    expect(screen.getByText('JSON archive')).toBeInTheDocument();
    expect(screen.getByText('snapshot-test.sqlite')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Create backup snapshot' }));
    await screen.findByText(/Snapshot created/);
    expect(fetchMock.mock.calls.filter(([url]) => url === '/api/backups')).toHaveLength(3);

    fireEvent.click(screen.getByRole('button', { name: 'Download lossless JSON export' }));
    await screen.findByText('JSON export download started.');
    expect(createObjectURL).toHaveBeenCalledOnce();
    expect(click).toHaveBeenCalledOnce();

    const upload = screen.getByLabelText('Restore archive (max 10 MiB)');
    const restoreButton = screen.getByRole('button', { name: 'Restore household data' });
    expect(restoreButton).toBeDisabled();
    fireEvent.change(upload, { target: { files: [file] } });
    expect(restoreButton).toBeDisabled();
    expect(restoreCalls).toBe(0);
    fireEvent.click(screen.getByRole('checkbox', { name: /I confirm/ }));
    expect(restoreButton).toBeEnabled();
    fireEvent.click(restoreButton);
    await screen.findByText(/Household data restored. Pre-restore snapshot/);
    expect(screen.getByText('pre-restore-test.sqlite')).toBeInTheDocument();
    expect(restoreCalls).toBe(1);
    expect(restoreButton).toBeDisabled();
    await waitFor(() => expect(revokeObjectURL).toHaveBeenCalledWith('blob:household-export'), { timeout: 2000 });
  });

  it('shows a failed backup and disables backup and restore controls offline', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (String(url).startsWith('/api/imports?')) return jsonResponse({ jobs: [] });
      if (url === '/api/backups') return jsonResponse({
        snapshots: [], enabled: false, last_status: 'failed', last_error: 'Could not prune old backups.',
        retention_count: 0, retention_days: 0,
      });
      return jsonResponse({ detail: 'Unexpected request' }, 404);
    });
    renderApp('/settings');
    await screen.findByText('Backup failed');
    expect(screen.getByText('Could not prune old backups.')).toBeInTheDocument();
    expect(screen.getByText('No automatic limits')).toBeInTheDocument();
    expect(screen.getByText('Automatic backups disabled')).toBeInTheDocument();

    act(() => setHostUnavailable(true));
    expect(screen.getByRole('button', { name: 'Create backup snapshot' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Download lossless JSON export' })).toBeDisabled();
    expect(screen.getByLabelText('Restore archive (max 10 MiB)')).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Restore household data' })).toBeDisabled();
  });

  it('shows restore rejection and keeps the selected file available to retry', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/backups') return jsonResponse({ snapshots: [] });
      if (String(url).startsWith('/api/imports?')) return jsonResponse({ jobs: [] });
      if (url === '/api/restore') return jsonResponse({ detail: 'Unsupported schema version' }, 400);
      return jsonResponse({ detail: 'Unexpected request' }, 404);
    });
    renderApp('/settings');
    const upload = await screen.findByLabelText('Restore archive (max 10 MiB)');
    const restore = screen.getByRole('button', { name: 'Restore household data' });
    const tooLarge = new File([new Uint8Array(10 * 1024 * 1024 + 1)], 'large.json');
    fireEvent.change(upload, { target: { files: [tooLarge] } });
    expect(screen.getByText('The restore archive exceeds 10 MiB.')).toBeInTheDocument();
    expect(restore).toBeDisabled();
    expect(fetchMock.mock.calls.some(([url]) => url === '/api/restore')).toBe(false);

    const file = new File(['{}'], 'invalid.json');
    fireEvent.change(upload, { target: { files: [file] } });
    fireEvent.click(screen.getByRole('checkbox', { name: /I confirm/ }));
    fireEvent.click(restore);
    expect(await screen.findByRole('alert')).toHaveTextContent('Unsupported schema version');
    expect(restore).toBeEnabled();
  });

  it('uploads Netflix 2-col CSV, prompts on ambiguous dates, and confirms DMY with CSRF token', async () => {
    const pendingJob = {
      id: 'job-ambig-1',
      profile_id: 'prof-1',
      format: 'netflix_csv_basic',
      source_sha256: 'abc123def456000000',
      status: 'pending_confirmation',
      requires_date_order: true,
      counts: {
        total_rows: 2,
        imported_events: 0,
        matched_records: 0,
        needs_review: 0,
        skipped_duplicates: 0,
        suppressed_tombstones: 0,
        skipped_supplemental: 0,
        skipped_manual: 0,
        failed_records: 0,
        ambiguous_date_samples: ['01/02/2025', '03/04/2025'],
      },
      created_at: '2026-02-01T12:00:00Z',
      records: [],
    };

    const confirmedJob = {
      ...pendingJob,
      date_order: 'DMY',
      status: 'completed',
      requires_date_order: false,
      counts: {
        ...pendingJob.counts,
        imported_events: 2,
        matched_records: 2,
        ambiguous_date_samples: undefined,
      },
      completed_at: '2026-02-01T12:01:00Z',
    };

    let uploadedWithCSRF = false;
    let confirmedWithDMYAndCSRF = false;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = (init?.method ?? 'GET').toUpperCase();
      const headers = new Headers(init?.headers);

      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/backups') return jsonResponse({ snapshots: [] });
      if (url.startsWith('/api/imports?')) return jsonResponse({ jobs: [] });
      if (url === '/api/imports' && method === 'POST') {
        uploadedWithCSRF = headers.get('X-CSRF-Token') === 'csrf-imports-token';
        return jsonResponse(pendingJob, 201);
      }
      if (url === '/api/imports/job-ambig-1' && method === 'GET') {
        return jsonResponse(confirmedWithDMYAndCSRF ? confirmedJob : pendingJob);
      }
      if (url === '/api/imports/job-ambig-1/confirm' && method === 'POST') {
        const body = JSON.parse(String(init?.body ?? '{}')) as {
          date_order?: string;
        };
        confirmedWithDMYAndCSRF =
          body.date_order === 'DMY' &&
          headers.get('X-CSRF-Token') === 'csrf-imports-token';
        return jsonResponse(confirmedJob);
      }
      return jsonResponse({ detail: `unhandled ${method} ${url}` }, 404);
    });

    renderApp('/settings');

    await screen.findByText(/Settings & Imports/i);

    const fileInput = screen.getByLabelText(/Import file/i);
    const csvFile = new File(
      ['Title,Date\nParasite,01/02/2025\nSquid Game,03/04/2025\n'],
      'ViewingActivity.csv',
      { type: 'text/csv' },
    );
    fireEvent.change(fileInput, { target: { files: [csvFile] } });
    fireEvent.click(screen.getByRole('button', { name: /Upload & Import/i }));

    await screen.findByTestId('date-order-confirmation');
    expect(screen.getByText(/01\/02\/2025, 03\/04\/2025/)).toBeInTheDocument();
    expect(uploadedWithCSRF).toBe(true);

    fireEvent.click(
      screen.getByRole('button', { name: /Confirm DMY \(DD\/MM\/YYYY\)/i }),
    );

    await waitFor(() => {
      expect(screen.getByTestId('import-job-status')).toHaveTextContent(
        'completed',
      );
    });
    expect(confirmedWithDMYAndCSRF).toBe(true);
    expect(
      screen.queryByTestId('date-order-confirmation'),
    ).not.toBeInTheDocument();
  });

  it('resolves an episodic review record by name and skips another record', async () => {
    const initialJob = {
      id: 'job-review-1',
      profile_id: 'prof-1',
      format: 'netflix_csv_gdpr',
      source_sha256: 'deadbeef1234',
      status: 'completed',
      requires_date_order: false,
      counts: {
        total_rows: 2,
        imported_events: 0,
        matched_records: 0,
        needs_review: 2,
        skipped_duplicates: 0,
        suppressed_tombstones: 0,
        skipped_supplemental: 0,
        skipped_manual: 0,
        failed_records: 0,
      },
      created_at: '2026-02-02T10:00:00Z',
      records: [
        {
          id: 'rec-1',
          import_job_id: 'job-review-1',
          match_status: 'needs_review',
          row_number: 2,
          raw_title: 'Squid Game: Season 1: Episode 1',
          season_number: 1,
          episode_number: 1,
          watched_date: '2025-03-16',
          profile_name: 'Living Room TV',
          review_reason: 'unmapped_profile',
          candidate_titles: [
            { title_id: 'title-squid', title: 'Squid Game', type: 'tv' },
          ],
          created_at: '2026-02-02T10:00:00Z',
        },
        {
          id: 'rec-2',
          import_job_id: 'job-review-1',
          target_profile_id: 'prof-1',
          match_status: 'needs_review',
          row_number: 3,
          raw_title: 'Unknown Indie Film',
          watched_date: '2025-03-17',
          review_reason: 'unresolved_title',
          created_at: '2026-02-02T10:00:00Z',
        },
      ],
    };

    let currentJob = initialJob;
    const confirmCalls: Array<{
      csrf: string | null;
      body: { resolutions?: Array<{ record_id: string; action?: string; title_id?: string; profile_id?: string; episode_id?: string }> };
    }> = [];

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = (init?.method ?? 'GET').toUpperCase();
      const headers = new Headers(init?.headers);

      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/backups') return jsonResponse({ snapshots: [] });
      if (url.startsWith('/api/imports?')) {
        return jsonResponse({ jobs: [currentJob] });
      }
      if (url === '/api/imports/job-review-1' && method === 'GET') {
        return jsonResponse(currentJob);
      }
      if (url === '/api/titles/title-squid' && method === 'GET') {
        return jsonResponse({
          id: 'title-squid',
          type: 'tv',
          hydration_status: 'complete',
          seasons: [
            {
              season_number: 1,
              episode_count: 1,
              episodes: [
                {
                  id: 'episode-1',
                  season_number: 1,
                  episode_number: 1,
                  name: 'Red Light, Green Light',
                },
              ],
            },
          ],
        });
      }
      if (url === '/api/imports/job-review-1/confirm' && method === 'POST') {
        const body = JSON.parse(String(init?.body ?? '{}')) as {
          resolutions?: Array<{
            record_id: string;
            action?: string;
            title_id?: string;
            profile_id?: string;
            episode_id?: string;
          }>;
        };
        confirmCalls.push({ csrf: headers.get('X-CSRF-Token'), body });
        const targetId = body.resolutions?.[0]?.record_id;
        const action = body.resolutions?.[0]?.action;
        currentJob = {
          ...currentJob,
          counts: {
            ...currentJob.counts,
            needs_review: Math.max(0, currentJob.counts.needs_review - 1),
            imported_events:
              action === 'resolve'
                ? currentJob.counts.imported_events + 1
                : currentJob.counts.imported_events,
            skipped_manual:
              action === 'skip'
                ? currentJob.counts.skipped_manual + 1
                : currentJob.counts.skipped_manual,
          },
          records: currentJob.records.map((r) =>
            r.id === targetId
              ? {
                  ...r,
                  match_status: action === 'skip' ? 'skipped' : 'matched',
                }
              : r,
          ),
        };
        return jsonResponse(currentJob);
      }
      return jsonResponse({ detail: `unhandled ${method} ${url}` }, 404);
    });

    renderApp('/settings');

    // Click the recent import job to inspect its review queue.
    const jobBtn = await screen.findByRole('button', {
      name: /Netflix GDPR CSV/i,
    });
    fireEvent.click(jobBtn);

    await screen.findByTestId('match-review-queue');
    expect(screen.getAllByTestId('review-record-row')).toHaveLength(2);

    fireEvent.click(screen.getByRole('button', { name: /Squid Game \(tv\)/i }));
    const picker = await screen.findByRole('combobox', {
      name: 'Episode for row 2',
    });
    expect(screen.getByRole('option', { name: 'S1E1 — Red Light, Green Light' }))
      .toHaveValue('episode-1');
    const [resolve] = screen.getAllByRole('button', {
      name: /Resolve match/i,
    });
    expect(resolve).toBeDisabled();
    fireEvent.change(picker, { target: { value: 'episode-1' } });
    expect(resolve).toBeEnabled();
    fireEvent.click(resolve);

    await waitFor(() => {
      expect(screen.getAllByTestId('review-record-row')).toHaveLength(1);
    });
    expect(confirmCalls[0]?.csrf).toBe('csrf-imports-token');
    expect(confirmCalls[0]?.body.resolutions?.[0]).toMatchObject({
      record_id: 'rec-1',
      action: 'resolve',
      title_id: 'title-squid',
      profile_id: 'prof-1',
      episode_id: 'episode-1',
    });

    // Skip the remaining unresolved row.
    fireEvent.click(screen.getByRole('button', { name: /^Skip$/i }));
    await waitFor(() => {
      expect(
        screen.queryByTestId('match-review-queue'),
      ).not.toBeInTheDocument();
    });
    expect(confirmCalls[1]?.csrf).toBe('csrf-imports-token');
    expect(confirmCalls[1]?.body.resolutions?.[0]).toMatchObject({
      record_id: 'rec-2',
      action: 'skip',
    });
  });

  it('renders About & Credits section with self-hosted TMDB logo and attribution notice', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (String(url).startsWith('/api/imports?')) return jsonResponse({ jobs: [] });
      if (url === '/api/backups') {
        return jsonResponse({
          backup_dir: './data/backups',
          schedule_enabled: true,
          json_export_enabled: false,
          retention_days: 30,
          max_count: 30,
          snapshots: [],
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });

    renderApp('/settings');

    expect(
      await screen.findByRole('heading', { name: 'About & Credits' }),
    ).toBeInTheDocument();
    const logo = screen.getByRole('img', { name: 'TMDB logo' });
    expect(logo).toHaveAttribute('src', '/icons/tmdb-logo.svg');
    expect(
      screen.getByText(
        'This product uses the TMDB API but is not endorsed or certified by TMDB.',
      ),
    ).toBeInTheDocument();
  });
});
