import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { useState, type FormEvent } from 'react';
import {
  ApiError,
  createProfile,
  deleteProfile,
  selectProfile,
  type Profile,
} from '../api/client';

interface ProfileSwitcherProps {
  profiles: Profile[];
  activeProfileId: string | null;
  unlockedProfileIds: string[];
  signOutError?: string | null;
  onSelected: (activeProfileId: string, unlockedProfileIds: string[]) => void;
  onProfilesChanged: () => void;
  onSignOut: () => void;
  onCancel?: () => void;
}

function getInitials(name: string): string {
  const parts = name.trim().split(/\s+/).filter(Boolean);
  if (parts.length === 0) return '?';
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
  return (parts[0][0] + parts[1][0]).toUpperCase();
}

export function ProfileSwitcher({
  profiles,
  activeProfileId,
  unlockedProfileIds,
  signOutError,
  onSelected,
  onProfilesChanged,
  onSignOut,
  onCancel,
}: ProfileSwitcherProps) {
  const [pinTarget, setPinTarget] = useState<Profile | null>(null);
  const [pinValue, setPinValue] = useState('');
  const [pinError, setPinError] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);

  const [showCreate, setShowCreate] = useState(false);
  const [manageMode, setManageMode] = useState(false);
  const [newName, setNewName] = useState('');
  const [newKind, setNewKind] = useState<'individual' | 'household'>('individual');
  const [newPin, setNewPin] = useState('');
  const [selectedMembers, setSelectedMembers] = useState<string[]>([]);
  const [formError, setFormError] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);

  const offline = useOffline();
  const individualProfiles = profiles.filter((p) => p.kind === 'individual');

  async function handleCardClick(profile: Profile) {
    setFormError(null);
    const isLocked =
      profile.is_locked ?? (profile.has_pin && !unlockedProfileIds.includes(profile.id));
    if (isLocked) {
      setPinTarget(profile);
      setPinValue('');
      setPinError(null);
      return;
    }

    setBusyId(profile.id);
    try {
      const resp = await selectProfile(profile.id);
      onSelected(resp.active_profile_id, resp.unlocked_profile_ids ?? []);
    } catch (err) {
      if (err instanceof ApiError) {
        setFormError(err.detail);
      } else {
        setFormError('Failed to select profile.');
      }
    } finally {
      setBusyId(null);
    }
  }

  async function handlePinSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!pinTarget) return;

    setBusyId(pinTarget.id);
    setPinError(null);
    try {
      const resp = await selectProfile(pinTarget.id, pinValue);
      setPinTarget(null);
      setPinValue('');
      onSelected(resp.active_profile_id, resp.unlocked_profile_ids ?? []);
    } catch (err) {
      if (err instanceof ApiError) {
        setPinError(err.detail);
      } else {
        setPinError('Failed to verify PIN.');
      }
    } finally {
      setBusyId(null);
    }
  }

  async function handleCreateSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmed = newName.trim();
    if (!trimmed) {
      setFormError('Profile name is required.');
      return;
    }
    if (newPin && !/^\d{4,6}$/.test(newPin)) {
      setFormError('PIN must be 4 to 6 digits.');
      return;
    }

    setCreating(true);
    setFormError(null);
    try {
      await createProfile({
        name: trimmed,
        kind: newKind,
        pin: newPin || undefined,
        member_profile_ids: newKind === 'household' ? selectedMembers : undefined,
      });
      setNewName('');
      setNewPin('');
      setSelectedMembers([]);
      setShowCreate(false);
      onProfilesChanged();
    } catch (err) {
      if (err instanceof ApiError) {
        setFormError(err.detail);
      } else {
        setFormError('Failed to create profile.');
      }
    } finally {
      setCreating(false);
    }
  }

  async function handleDelete(profile: Profile) {
    setBusyId(profile.id);
    setFormError(null);
    try {
      await deleteProfile(profile.id);
      onProfilesChanged();
    } catch (err) {
      if (err instanceof ApiError) {
        setFormError(err.detail);
      } else {
        setFormError('Failed to delete profile.');
      }
    } finally {
      setBusyId(null);
    }
  }

  function toggleMember(memberId: string) {
    setSelectedMembers((prev) =>
      prev.includes(memberId)
        ? prev.filter((id) => id !== memberId)
        : [...prev, memberId],
    );
  }

  return (
    <div className="min-h-screen bg-slate-950 px-4 py-12 text-slate-100">
      <div className="mx-auto max-w-4xl">
        <div className="flex flex-wrap items-center justify-between gap-4">
          <div>
            <h2 className="text-2xl font-semibold tracking-tight text-white">
              Who&apos;s watching?
            </h2>
            <p className="mt-1 text-sm text-slate-400">
              Choose an individual or shared household profile.
            </p>
          </div>
          <div className="flex items-center gap-2">
            {onCancel && (
              <button
                type="button"
                onClick={onCancel}
                className="rounded-lg border border-slate-700 px-3 py-1.5 text-sm font-medium text-slate-300 transition hover:bg-slate-800 hover:text-white"
              >
                Back
              </button>
            )}
            {profiles.length > 0 && (
              <button
                type="button"
                disabled={offline}
                title={offline ? OFFLINE_MESSAGE : undefined}
                onClick={() => setManageMode((v) => !v)}
                className="rounded-lg border border-slate-700 px-3 py-1.5 text-sm font-medium text-slate-300 transition hover:bg-slate-800 hover:text-white"
              >
                {manageMode ? 'Done managing' : 'Manage profiles'}
              </button>
            )}
            <button
              type="button"
              disabled={offline}
              title={offline ? OFFLINE_MESSAGE : undefined}
              onClick={onSignOut}
              className="rounded-lg border border-slate-700 px-3 py-1.5 text-sm font-medium text-slate-300 transition hover:border-rose-500/50 hover:text-rose-200"
            >
              Sign out
            </button>
          </div>
        </div>

        {(formError || signOutError) && (
          <div
            role="alert"
            className="mt-6 rounded-lg border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-sm text-rose-200"
          >
            {formError ?? signOutError}
          </div>
        )}

        <div className="mt-8 grid gap-4 sm:grid-cols-2 md:grid-cols-3">
          {profiles.map((profile) => {
            const isLocked =
              profile.is_locked ??
              (profile.has_pin && !unlockedProfileIds.includes(profile.id));
            const isActive = activeProfileId === profile.id;
            const isHousehold = profile.kind === 'household';

            return (
              <div
                key={profile.id}
                className={`flex flex-col justify-between rounded-2xl border p-5 transition ${
                  isActive
                    ? 'border-sky-400/60 bg-slate-900'
                    : 'border-slate-800 bg-slate-900/60 hover:border-slate-600'
                }`}
              >
                <button
                  type="button"
                  disabled={offline || busyId === profile.id}
                  onClick={() => handleCardClick(profile)}
                  className="flex flex-col items-center text-center focus:outline-none disabled:opacity-60"
                >
                  <div
                    className={`flex h-16 w-16 items-center justify-center rounded-2xl text-xl font-bold ${
                      isHousehold
                        ? 'bg-indigo-500/20 text-indigo-300 ring-1 ring-indigo-400/40'
                        : 'bg-sky-500/20 text-sky-300 ring-1 ring-sky-400/40'
                    }`}
                  >
                    {getInitials(profile.name)}
                  </div>
                  <span className="mt-3 text-base font-semibold text-white">
                    {profile.name}
                  </span>
                  <div className="mt-2 flex flex-wrap items-center justify-center gap-1.5">
                    <span
                      className={`rounded-full px-2.5 py-0.5 text-xs font-medium ${
                        isHousehold
                          ? 'bg-indigo-500/15 text-indigo-300'
                          : 'bg-slate-800 text-slate-300'
                      }`}
                    >
                      {profile.kind}
                    </span>
                    {profile.has_pin && (
                      <span className="rounded-full bg-amber-500/15 px-2.5 py-0.5 text-xs font-medium text-amber-300">
                        {isLocked ? 'PIN locked' : 'PIN unlocked'}
                      </span>
                    )}
                  </div>
                </button>

                {manageMode && (
                  <div className="mt-4 border-t border-slate-800 pt-3 text-center">
                    <button
                      type="button"
                      disabled={offline || busyId === profile.id}
                      onClick={() => handleDelete(profile)}
                      className="text-xs font-medium text-rose-300 hover:text-rose-200 disabled:opacity-50"
                    >
                      Delete profile
                    </button>
                  </div>
                )}
              </div>
            );
          })}

          <button
            type="button"
            onClick={() => setShowCreate((v) => !v)}
            className="flex min-h-[172px] flex-col items-center justify-center rounded-2xl border border-dashed border-slate-700 bg-slate-900/30 p-5 text-slate-300 transition hover:border-sky-400/60 hover:text-white"
          >
            <span className="text-2xl font-light">+</span>
            <span className="mt-1 text-sm font-medium">Add profile</span>
          </button>
        </div>

        {showCreate && (
          <form
            onSubmit={handleCreateSubmit}
            className="mt-8 rounded-2xl border border-slate-800 bg-slate-900/80 p-6"
          >
            <h3 className="text-lg font-semibold text-white">Create profile</h3>
            <div className="mt-4 grid gap-4 sm:grid-cols-2">
              <div>
                <label
                  htmlFor="new-profile-name"
                  className="block text-sm font-medium text-slate-200"
                >
                  Profile name
                </label>
                <input
                  id="new-profile-name"
                  type="text"
                  required
                  maxLength={80}
                  value={newName}
                  onChange={(e) => setNewName(e.target.value)}
                  placeholder="e.g. Henry or Living Room"
                  className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none"
                />
              </div>

              <div>
                <label
                  htmlFor="new-profile-kind"
                  className="block text-sm font-medium text-slate-200"
                >
                  Profile type
                </label>
                <select
                  id="new-profile-kind"
                  value={newKind}
                  onChange={(e) =>
                    setNewKind(e.target.value as 'individual' | 'household')
                  }
                  className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white focus:border-sky-400 focus:outline-none"
                >
                  <option value="individual">Individual viewer</option>
                  <option value="household">Shared household</option>
                </select>
              </div>

              <div>
                <label
                  htmlFor="new-profile-pin"
                  className="block text-sm font-medium text-slate-200"
                >
                  Optional PIN (4–6 digits)
                </label>
                <input
                  id="new-profile-pin"
                  type="password"
                  inputMode="numeric"
                  pattern="\d{4,6}"
                  maxLength={6}
                  value={newPin}
                  onChange={(e) => setNewPin(e.target.value.replace(/\D/g, ''))}
                  placeholder="Leave blank for no PIN"
                  className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none"
                />
              </div>

              {newKind === 'household' && individualProfiles.length > 0 && (
                <div>
                  <span className="block text-sm font-medium text-slate-200">
                    Household members
                  </span>
                  <div className="mt-2 flex flex-wrap gap-2">
                    {individualProfiles.map((member) => (
                      <label
                        key={member.id}
                        className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-slate-200"
                      >
                        <input
                          type="checkbox"
                          checked={selectedMembers.includes(member.id)}
                          onChange={() => toggleMember(member.id)}
                        />
                        {member.name}
                      </label>
                    ))}
                  </div>
                </div>
              )}
            </div>

            <div className="mt-5 flex justify-end gap-2">
              <button
                type="button"
                onClick={() => setShowCreate(false)}
                className="rounded-lg border border-slate-700 px-3.5 py-2 text-sm font-medium text-slate-300 hover:bg-slate-800"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={offline || creating}
                className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 hover:bg-sky-400 disabled:opacity-60"
              >
                {creating ? 'Creating...' : 'Create profile'}
              </button>
            </div>
          </form>
        )}

        {pinTarget && (
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="pin-modal-title"
            className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 px-4 backdrop-blur-sm"
          >
            <form
              onSubmit={handlePinSubmit}
              className="w-full max-w-sm rounded-2xl border border-slate-700 bg-slate-900 p-6 shadow-2xl"
            >
              <h3 id="pin-modal-title" className="text-lg font-semibold text-white">
                Unlock {pinTarget.name}
              </h3>
              <p className="mt-1 text-sm text-slate-400">
                Enter the 4–6 digit profile PIN to continue.
              </p>

              <div className="mt-4">
                <label htmlFor="profile-pin-input" className="sr-only">
                  Profile PIN
                </label>
                <input
                  id="profile-pin-input"
                  type="password"
                  inputMode="numeric"
                  autoFocus
                  maxLength={6}
                  value={pinValue}
                  onChange={(e) => setPinValue(e.target.value.replace(/\D/g, ''))}
                  placeholder="Enter PIN"
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-center text-lg tracking-widest text-white focus:border-sky-400 focus:outline-none"
                />
              </div>

              {pinError && (
                <div
                  role="alert"
                  className="mt-3 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-sm text-rose-200"
                >
                  {pinError}
                </div>
              )}

              <div className="mt-5 flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => {
                    setPinTarget(null);
                    setPinValue('');
                    setPinError(null);
                  }}
                  className="rounded-lg border border-slate-700 px-3.5 py-2 text-sm font-medium text-slate-300 hover:bg-slate-800"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={offline || busyId === pinTarget.id || pinValue.length < 4}
                  className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 hover:bg-sky-400 disabled:opacity-60"
                >
                  {busyId === pinTarget.id ? 'Unlocking...' : 'Unlock'}
                </button>
              </div>
            </form>
          </div>
        )}
      </div>
    </div>
  );
}
