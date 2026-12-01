import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { useState, type FormEvent } from 'react';
import { ApiError, login, type SessionResponse } from '../api/client';

interface SignInScreenProps {
  onSignedIn: (session: SessionResponse) => void;
}

export function SignInScreen({ onSignedIn }: SignInScreenProps) {
  const offline = useOffline();
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!password) {
      setError('Please enter the household password.');
      return;
    }

    setSubmitting(true);
    setError(null);
    try {
      const session = await login(password);
      setPassword('');
      onSignedIn(session);
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 429) {
          setError(
            err.retryAfter
              ? `Too many sign-in attempts. Please try again in ${err.retryAfter}s.`
              : 'Too many sign-in attempts. Please wait and try again.',
          );
        } else {
          setError(err.detail);
        }
      } else {
        setError('Unable to reach the server. Check your connection and try again.');
      }
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-950 px-4 py-12 text-slate-100">
      <div className="w-full max-w-md rounded-2xl border border-slate-800 bg-slate-900/80 p-8 shadow-xl backdrop-blur">
        <div className="flex items-center gap-3">
          <img src="/favicon.svg" alt="" className="h-10 w-10" />
          <div>
            <h1 className="text-xl font-semibold tracking-tight text-white">
              Personal Media Hub
            </h1>
            <p className="text-xs text-slate-400">Household sign in</p>
          </div>
        </div>

        <p className="mt-4 text-sm text-slate-300">
          Enter your household password to unlock your local library, watch
          history, and subscriptions.
        </p>

        <form onSubmit={handleSubmit} className="mt-6 space-y-4">
          <div>
            <label
              htmlFor="household-password"
              className="block text-sm font-medium text-slate-200"
            >
              Household password
            </label>
            <input
              id="household-password"
              name="password"
              type="password"
              autoComplete="current-password"
              required
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              disabled={offline || submitting}
              placeholder="Enter household password"
              className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/30 disabled:opacity-60"
            />
          </div>

          {error && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3.5 py-2.5 text-sm text-rose-200"
            >
              {error}
            </div>
          )}

          <button
            type="submit"
            title={offline ? OFFLINE_MESSAGE : undefined}
            disabled={offline || submitting}
            className="w-full rounded-lg bg-sky-500 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-400/50 disabled:cursor-not-allowed disabled:opacity-60"
          >
            {submitting ? 'Signing in...' : 'Sign in'}
          </button>
        </form>
      </div>
    </div>
  );
}
