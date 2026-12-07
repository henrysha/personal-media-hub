import { useState, type FormEvent } from 'react';
import { ApiError, changePassword } from '../api/client';
import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { ErrorAlert } from './libraryUi';

const MIN_PASSWORD_LENGTH = 8;
const MAX_PASSWORD_BYTES = 1024;

export function HouseholdPasswordCard() {
  const offline = useOffline();
  const [currentPassword, setCurrentPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError(null);
    setSuccess(null);

    if (!currentPassword) {
      setError('Please enter your current household password.');
      return;
    }
    if (!newPassword || newPassword.length < MIN_PASSWORD_LENGTH) {
      setError(`New password must be at least ${MIN_PASSWORD_LENGTH} characters.`);
      return;
    }
    if (new TextEncoder().encode(newPassword).length > MAX_PASSWORD_BYTES) {
      setError(`New password must be at most ${MAX_PASSWORD_BYTES} bytes.`);
      return;
    }
    if (newPassword !== confirmPassword) {
      setError('New password and confirmation do not match.');
      return;
    }

    setSubmitting(true);
    try {
      await changePassword({
        current_password: currentPassword,
        new_password: newPassword,
      });
      setCurrentPassword('');
      setNewPassword('');
      setConfirmPassword('');
      setSuccess(
        'Household password updated. Other active sessions have been signed out.',
      );
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 429) {
          setError(
            err.retryAfter
              ? `Too many password change attempts. Please try again in ${err.retryAfter}s.`
              : 'Too many password change attempts. Please wait and try again.',
          );
        } else {
          setError(err.detail);
        }
      } else if (err instanceof Error && err.message) {
        setError(err.message);
      } else {
        setError('Unable to update the household password. Please try again.');
      }
    } finally {
      setSubmitting(false);
    }
  }

  const busy = offline || submitting;

  return (
    <section
      aria-labelledby="household-password-title"
      className="space-y-5 rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm"
    >
      <div className="space-y-1">
        <h2
          id="household-password-title"
          className="text-xl font-semibold text-white"
        >
          Household Password
        </h2>
        <p className="text-sm text-slate-300">
          Update the shared household password. Changing it signs out all other
          devices while keeping this session active.
        </p>
      </div>

      <form onSubmit={handleSubmit} noValidate className="max-w-md space-y-4">
        <div>
          <label
            htmlFor="settings-current-password"
            className="block text-sm font-medium text-slate-200"
          >
            Current password
          </label>
          <input
            id="settings-current-password"
            name="current_password"
            type="password"
            autoComplete="current-password"
            value={currentPassword}
            onChange={(e) => setCurrentPassword(e.target.value)}
            disabled={busy}
            className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/30 disabled:opacity-60"
          />
        </div>

        <div>
          <label
            htmlFor="settings-new-password"
            className="block text-sm font-medium text-slate-200"
          >
            New password
          </label>
          <input
            id="settings-new-password"
            name="new_password"
            type="password"
            autoComplete="new-password"
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
            disabled={busy}
            className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/30 disabled:opacity-60"
          />
          <p className="mt-1 text-xs text-slate-400">
            At least {MIN_PASSWORD_LENGTH} characters.
          </p>
        </div>

        <div>
          <label
            htmlFor="settings-confirm-password"
            className="block text-sm font-medium text-slate-200"
          >
            Confirm new password
          </label>
          <input
            id="settings-confirm-password"
            name="confirm_password"
            type="password"
            autoComplete="new-password"
            value={confirmPassword}
            onChange={(e) => setConfirmPassword(e.target.value)}
            disabled={busy}
            className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/30 disabled:opacity-60"
          />
        </div>

        {error && <ErrorAlert message={error} />}

        {success && (
          <p
            role="status"
            className="rounded-lg border border-emerald-500/40 bg-emerald-500/10 px-3.5 py-2.5 text-sm text-emerald-200"
          >
            {success}
          </p>
        )}

        <button
          type="submit"
          disabled={busy}
          title={offline ? OFFLINE_MESSAGE : undefined}
          className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/50 disabled:cursor-not-allowed disabled:opacity-60"
        >
          {submitting ? 'Updating password…' : 'Update password'}
        </button>
      </form>
    </section>
  );
}
