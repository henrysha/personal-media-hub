import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { useMemo, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  createSubscription,
  getSubscriptionInsights,
  listProviders,
  listSubscriptions,
  patchSubscription,
  type CreateSubscriptionBody,
  type PatchSubscriptionBody,
  type Provider,
  type Subscription,
} from '../api/client';
import { useActiveProfileId } from '../hooks/useLibrary';
import { ErrorAlert, errorMessage } from './libraryUi';

export function currencyFractionDigits(currency: string): number {
  const cur = (currency || 'USD').trim().toUpperCase();
  if (cur.length !== 3) {
    return 2;
  }
  try {
    const resolved = new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: cur,
    }).resolvedOptions();
    return resolved.maximumFractionDigits ?? 2;
  } catch {
    return 2;
  }
}

export function minorToMajor(minor: number, currency: string): number {
  const digits = currencyFractionDigits(currency);
  return minor / Math.pow(10, digits);
}

export function majorToMinor(major: number, currency: string): number {
  const digits = currencyFractionDigits(currency);
  return Math.round(major * Math.pow(10, digits));
}

export function formatMoneyMinor(minor: number, currency: string): string {
  const cur = (currency || 'USD').trim().toUpperCase();
  const digits = currencyFractionDigits(cur);
  const amount = minor / Math.pow(10, digits);
  try {
    return new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: cur,
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    }).format(amount);
  } catch {
    return `${cur} ${amount.toFixed(digits)}`;
  }
}

function formatHours(seconds: number): string {
  return `${(seconds / 3600).toFixed(1)}h`;
}

type EntitlementDraft = {
  provider_id: string;
  plan_tier: string;
  cost_weight: string;
};

function todayISO(): string {
  return new Date().toISOString().slice(0, 10);
}

function SubscriptionFormModal({
  providers,
  reportingCurrency,
  initial,
  onClose,
  onSaved,
}: {
  providers: Provider[];
  reportingCurrency: string;
  initial?: Subscription;
  onClose: () => void;
  onSaved: () => void;
}) {
  const offline = useOffline();
  const isEdit = Boolean(initial);
  const [name, setName] = useState(initial?.name ?? '');
  const [billingInterval, setBillingInterval] = useState<
    'monthly' | 'quarterly' | 'annual' | 'weekly' | 'custom_months'
  >(initial?.billing_interval ?? 'monthly');
  const [intervalMonths, setIntervalMonths] = useState(
    String(initial?.interval_months ?? 1),
  );
  const [status, setStatus] = useState<'active' | 'paused' | 'canceled' | 'expired'>(
    initial?.status ?? 'active',
  );
  const [planTier, setPlanTier] = useState<'paid' | 'free'>(
    initial?.plan_tier ?? 'paid',
  );
  const [startedOn, setStartedOn] = useState(initial?.started_on ?? todayISO());
  const [endedOn, setEndedOn] = useState(initial?.ended_on ?? '');
  const [nextRenewalOn, setNextRenewalOn] = useState(initial?.next_renewal_on ?? '');
  const [mustKeep, setMustKeep] = useState(initial?.must_keep ?? false);
  const [commitmentUntil, setCommitmentUntil] = useState(
    initial?.commitment_until ?? '',
  );
  const [notes, setNotes] = useState(initial?.notes ?? '');

  // Price period fields (initial period on create, optional append period on edit)
  const initialCurrency =
    initial?.active_price_period?.currency ?? reportingCurrency;
  const initialDigits = currencyFractionDigits(initialCurrency);
  const [addPricePeriod, setAddPricePeriod] = useState(!isEdit);
  const [currency, setCurrency] = useState(initialCurrency);
  const [amountMajor, setAmountMajor] = useState(
    initial?.active_price_period
      ? minorToMajor(
          initial.active_price_period.amount_minor,
          initialCurrency,
        ).toFixed(initialDigits)
      : (15.99).toFixed(initialDigits),
  );
  const [fxRate, setFxRate] = useState(
    String(initial?.active_price_period?.reporting_fx_rate ?? 1),
  );
  const [effectiveFrom, setEffectiveFrom] = useState(
    isEdit ? todayISO() : initial?.started_on ?? todayISO(),
  );
  const [effectiveTo, setEffectiveTo] = useState('');
  const [closePreviousPeriod, setClosePreviousPeriod] = useState(true);

  const [entitlements, setEntitlements] = useState<EntitlementDraft[]>(() => {
    if (initial?.entitlements && initial.entitlements.length > 0) {
      return initial.entitlements.map((e) => ({
        provider_id: e.provider_id,
        plan_tier: e.plan_tier ?? '',
        cost_weight: String(e.cost_weight),
      }));
    }
    return [
      {
        provider_id: providers[0]?.id ?? 'netflix',
        plan_tier: '',
        cost_weight: '1',
      },
    ];
  });

  const [formError, setFormError] = useState<string | null>(null);

  const saveMutation = useMutation({
    mutationFn: async () => {
      const parsedEnts = entitlements.map((e) => ({
        provider_id: e.provider_id,
        plan_tier: e.plan_tier.trim() || undefined,
        cost_weight: Number(e.cost_weight) || 1,
      }));

      const normalizedCurrency = currency.trim().toUpperCase();
      const amountMinor = majorToMinor(Number(amountMajor), normalizedCurrency);
      const parsedFX =
        normalizedCurrency === reportingCurrency.toUpperCase()
          ? 1
          : Number(fxRate);

      if (!isEdit) {
        const body: CreateSubscriptionBody = {
          name: name.trim(),
          billing_interval: billingInterval,
          interval_months:
            billingInterval === 'custom_months'
              ? Math.max(1, Number(intervalMonths) || 1)
              : undefined,
          started_on: startedOn,
          ended_on: endedOn || undefined,
          next_renewal_on: nextRenewalOn || undefined,
          status,
          plan_tier: planTier,
          must_keep: mustKeep,
          commitment_until: commitmentUntil || undefined,
          notes: notes.trim() || undefined,
          entitlements: parsedEnts,
          price_periods: [
            {
              currency: normalizedCurrency,
              amount_minor: amountMinor,
              reporting_fx_rate: parsedFX,
              effective_from: effectiveFrom,
              effective_to: effectiveTo || undefined,
            },
          ],
        };
        return createSubscription(body);
      }

      const body: PatchSubscriptionBody = {
        name: name.trim(),
        billing_interval: billingInterval,
        interval_months:
          billingInterval === 'custom_months'
            ? Math.max(1, Number(intervalMonths) || 1)
            : undefined,
        started_on: startedOn,
        ended_on: endedOn,
        next_renewal_on: nextRenewalOn,
        status,
        plan_tier: planTier,
        must_keep: mustKeep,
        commitment_until: commitmentUntil,
        notes: notes.trim(),
        entitlements: parsedEnts,
      };
      if (addPricePeriod) {
        body.append_price_period = {
          currency: normalizedCurrency,
          amount_minor: amountMinor,
          reporting_fx_rate: parsedFX,
          effective_from: effectiveFrom,
          effective_to: effectiveTo || undefined,
        };
        body.close_previous_period = closePreviousPeriod;
      }
      return patchSubscription(initial!.id, body);
    },
    onSuccess: () => {
      onSaved();
      onClose();
    },
    onError: (err) => {
      setFormError(errorMessage(err, 'Failed to save subscription.'));
    },
  });

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setFormError(null);
    if (!name.trim()) {
      setFormError('Plan name is required.');
      return;
    }
    if (entitlements.length === 0) {
      setFormError('Select at least one streaming provider.');
      return;
    }
    saveMutation.mutate();
  }

  const needsManualFX =
    currency.trim().toUpperCase() !== reportingCurrency.toUpperCase();

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby="sub-modal-title"
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4 backdrop-blur-sm"
    >
      <div className="max-h-[90vh] w-full max-w-2xl overflow-y-auto rounded-2xl border border-slate-700 bg-slate-900 p-6 shadow-xl">
        <div className="flex items-center justify-between gap-4">
          <h3 id="sub-modal-title" className="text-lg font-semibold text-white">
            {isEdit ? `Edit ${initial?.name}` : 'Add subscription'}
          </h3>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-300 hover:text-white"
          >
            Close
          </button>
        </div>

        <form onSubmit={handleSubmit} className="mt-4 space-y-4">
          {formError && <ErrorAlert message={formError} />}

          <div className="grid gap-3 sm:grid-cols-3">
            <label className="block space-y-1 text-xs text-slate-300">
              <span>Plan name</span>
              <input
                type="text"
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="e.g. Netflix Standard or Disney+ Hulu Bundle"
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              />
            </label>

            <label className="block space-y-1 text-xs text-slate-300">
              <span>Status</span>
              <select
                value={status}
                onChange={(e) =>
                  setStatus(
                    e.target.value as 'active' | 'paused' | 'canceled' | 'expired',
                  )
                }
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              >
                <option value="active">Active</option>
                <option value="paused">Paused</option>
                <option value="canceled">Canceled</option>
                <option value="expired">Expired</option>
              </select>
            </label>

            <label className="block space-y-1 text-xs text-slate-300">
              <span>Plan tier</span>
              <select
                value={planTier}
                onChange={(e) => {
                  const next = e.target.value as 'paid' | 'free';
                  setPlanTier(next);
                  if (!isEdit && next === 'free' && Number(amountMajor) === 15.99) {
                    setAmountMajor((0).toFixed(currencyFractionDigits(currency)));
                  }
                }}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              >
                <option value="paid">Paid (flatrate + ads)</option>
                <option value="free">Free (free + ads only)</option>
              </select>
            </label>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <label className="block space-y-1 text-xs text-slate-300">
              <span>Billing interval</span>
              <select
                value={billingInterval}
                onChange={(e) =>
                  setBillingInterval(
                    e.target.value as
                      | 'monthly'
                      | 'quarterly'
                      | 'annual'
                      | 'weekly'
                      | 'custom_months',
                  )
                }
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              >
                <option value="monthly">Monthly</option>
                <option value="quarterly">Quarterly</option>
                <option value="annual">Annual</option>
                <option value="weekly">Weekly</option>
                <option value="custom_months">Custom months</option>
              </select>
            </label>

            {billingInterval === 'custom_months' && (
              <label className="block space-y-1 text-xs text-slate-300">
                <span>Interval months</span>
                <input
                  type="number"
                  min={1}
                  value={intervalMonths}
                  onChange={(e) => setIntervalMonths(e.target.value)}
                  className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
                />
              </label>
            )}

            <label className="block space-y-1 text-xs text-slate-300">
              <span>Started on</span>
              <input
                type="date"
                required
                value={startedOn}
                onChange={(e) => setStartedOn(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              />
            </label>

            <label className="block space-y-1 text-xs text-slate-300">
              <span>Next renewal</span>
              <input
                type="date"
                value={nextRenewalOn}
                onChange={(e) => setNextRenewalOn(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              />
            </label>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <label className="block space-y-1 text-xs text-slate-300">
              <span>Commitment until</span>
              <input
                type="date"
                value={commitmentUntil}
                onChange={(e) => setCommitmentUntil(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              />
            </label>

            <label className="block space-y-1 text-xs text-slate-300">
              <span>Ended on (optional)</span>
              <input
                type="date"
                value={endedOn}
                onChange={(e) => setEndedOn(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              />
            </label>

            <label className="flex items-center gap-2 pt-5 text-sm text-slate-200">
              <input
                type="checkbox"
                checked={mustKeep}
                onChange={(e) => setMustKeep(e.target.checked)}
                className="h-4 w-4 rounded border-slate-700 bg-slate-950"
              />
              <span>Must keep (lock in planner)</span>
            </label>
          </div>

          <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
            <div className="flex items-center justify-between">
              <h4 className="text-sm font-medium text-white">
                Entitled providers &amp; bundle weights
              </h4>
              <button
                type="button"
                onClick={() =>
                  setEntitlements((prev) => [
                    ...prev,
                    {
                      provider_id:
                        providers.find(
                          (p) => !prev.some((x) => x.provider_id === p.id),
                        )?.id ??
                        providers[0]?.id ??
                        'netflix',
                      plan_tier: '',
                      cost_weight: '1',
                    },
                  ])
                }
                className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-sky-300 hover:border-sky-400/50"
              >
                + Add provider
              </button>
            </div>
            <div className="space-y-2">
              {entitlements.map((ent, idx) => (
                <div key={idx} className="grid gap-2 sm:grid-cols-12">
                  <select
                    aria-label={`Provider ${idx + 1}`}
                    value={ent.provider_id}
                    onChange={(e) =>
                      setEntitlements((prev) =>
                        prev.map((row, i) =>
                          i === idx ? { ...row, provider_id: e.target.value } : row,
                        ),
                      )
                    }
                    className="sm:col-span-5 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-sm text-white"
                  >
                    {providers.map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.display_name}
                      </option>
                    ))}
                  </select>
                  <input
                    type="text"
                    aria-label={`Plan tier ${idx + 1}`}
                    placeholder="Tier (optional)"
                    value={ent.plan_tier}
                    onChange={(e) =>
                      setEntitlements((prev) =>
                        prev.map((row, i) =>
                          i === idx ? { ...row, plan_tier: e.target.value } : row,
                        ),
                      )
                    }
                    className="sm:col-span-4 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-sm text-white"
                  />
                  <input
                    type="number"
                    step="0.1"
                    min="0.1"
                    aria-label={`Cost weight ${idx + 1}`}
                    placeholder="Weight"
                    value={ent.cost_weight}
                    onChange={(e) =>
                      setEntitlements((prev) =>
                        prev.map((row, i) =>
                          i === idx ? { ...row, cost_weight: e.target.value } : row,
                        ),
                      )
                    }
                    className="sm:col-span-2 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-sm text-white"
                  />
                  {entitlements.length > 1 && (
                    <button
                      type="button"
                      onClick={() =>
                        setEntitlements((prev) => prev.filter((_, i) => i !== idx))
                      }
                      className="sm:col-span-1 rounded-lg border border-slate-700 px-2 py-1 text-xs text-rose-300 hover:border-rose-400/50"
                    >
                      ×
                    </button>
                  )}
                </div>
              ))}
            </div>
          </div>

          <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-4 space-y-3">
            <div className="flex items-center justify-between">
              <h4 className="text-sm font-medium text-white">
                {isEdit ? 'Append dated price period' : 'Initial dated price period'}
              </h4>
              {isEdit && (
                <label className="flex items-center gap-2 text-xs text-slate-300">
                  <input
                    type="checkbox"
                    checked={addPricePeriod}
                    onChange={(e) => setAddPricePeriod(e.target.checked)}
                  />
                  <span>Record a price change</span>
                </label>
              )}
            </div>

            {addPricePeriod && (
              <div className="space-y-3">
                <div className="grid gap-3 sm:grid-cols-3">
                  <label className="block space-y-1 text-xs text-slate-300">
                    <span>Currency (ISO 4217)</span>
                    <input
                      type="text"
                      maxLength={3}
                      value={currency}
                      onChange={(e) => setCurrency(e.target.value.toUpperCase())}
                      className="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-sm uppercase text-white"
                    />
                  </label>

                  <label className="block space-y-1 text-xs text-slate-300">
                    <span>Amount ({currency || reportingCurrency})</span>
                    <input
                      type="number"
                      step={
                        currencyFractionDigits(currency || reportingCurrency) === 0
                          ? '1'
                          : (1 / Math.pow(10, currencyFractionDigits(currency || reportingCurrency))).toFixed(
                              currencyFractionDigits(currency || reportingCurrency),
                            )
                      }
                      min="0"
                      required
                      value={amountMajor}
                      onChange={(e) => setAmountMajor(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-sm text-white"
                    />
                  </label>

                  <label className="block space-y-1 text-xs text-slate-300">
                    <span>FX rate to {reportingCurrency}</span>
                    <input
                      type="number"
                      step="0.0001"
                      min="0.0001"
                      disabled={!needsManualFX}
                      value={needsManualFX ? fxRate : '1'}
                      onChange={(e) => setFxRate(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-sm text-white disabled:opacity-50"
                    />
                  </label>
                </div>

                <div className="grid gap-3 sm:grid-cols-2">
                  <label className="block space-y-1 text-xs text-slate-300">
                    <span>Effective from</span>
                    <input
                      type="date"
                      required
                      value={effectiveFrom}
                      onChange={(e) => setEffectiveFrom(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-sm text-white"
                    />
                  </label>

                  <label className="block space-y-1 text-xs text-slate-300">
                    <span>Effective to (optional)</span>
                    <input
                      type="date"
                      value={effectiveTo}
                      onChange={(e) => setEffectiveTo(e.target.value)}
                      className="w-full rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-sm text-white"
                    />
                  </label>
                </div>

                {isEdit && (
                  <label className="flex items-center gap-2 text-xs text-slate-300">
                    <input
                      type="checkbox"
                      checked={closePreviousPeriod}
                      onChange={(e) => setClosePreviousPeriod(e.target.checked)}
                    />
                    <span>
                      Close prior open-ended price period on the day before effective_from
                    </span>
                  </label>
                )}
              </div>
            )}
          </div>

          <label className="block space-y-1 text-xs text-slate-300">
            <span>Notes</span>
            <textarea
              rows={2}
              value={notes}
              onChange={(e) => setNotes(e.target.value)}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
            />
          </label>

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-slate-700 px-4 py-2 text-sm text-slate-300 hover:text-white"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={offline || saveMutation.isPending}
              title={offline ? OFFLINE_MESSAGE : undefined}
              className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-slate-950 hover:bg-sky-400 disabled:opacity-60"
            >
              {saveMutation.isPending ? 'Saving...' : isEdit ? 'Save changes' : 'Create plan'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}

export function SubscriptionsPage() {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const activeProfileId = useActiveProfileId();

  const [windowDays, setWindowDays] = useState(30);
  const [scope, setScope] = useState<'household' | 'profile'>('household');
  const [coverageTarget, setCoverageTarget] = useState(0.8);
  const [showCreateModal, setShowCreateModal] = useState(false);
  const [editingSub, setEditingSub] = useState<Subscription | null>(null);

  const providersQuery = useQuery({
    queryKey: ['providers'],
    queryFn: ({ signal }) => listProviders(undefined, signal),
    retry: false,
  });

  const subsQuery = useQuery({
    queryKey: ['subscriptions'],
    queryFn: ({ signal }) => listSubscriptions(signal),
    retry: false,
  });

  const insightsQuery = useQuery({
    queryKey: [
      'subscription-insights',
      scope === 'profile' ? activeProfileId : 'household',
      windowDays,
      coverageTarget,
    ],
    queryFn: ({ signal }) =>
      getSubscriptionInsights(
        {
          profileId:
            scope === 'profile' && activeProfileId ? activeProfileId : undefined,
          windowDays,
          coverageTarget,
        },
        signal,
      ),
    retry: false,
  });

  const invalidateAll = () => {
    void queryClient.invalidateQueries({ queryKey: ['subscriptions'] });
    void queryClient.invalidateQueries({ queryKey: ['subscription-insights'] });
    void queryClient.invalidateQueries({ queryKey: ['home'] });
    void queryClient.invalidateQueries({ queryKey: ['discover'] });
    void queryClient.invalidateQueries({ queryKey: ['recommendations'] });
  };

  const subs = subsQuery.data?.subscriptions ?? [];
  const providers = providersQuery.data?.providers ?? [];
  const reportingCurrency =
    insightsQuery.data?.reporting_currency ??
    subsQuery.data?.reporting_currency ??
    providersQuery.data?.reporting_currency ??
    'USD';

  const subNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const s of subs) {
      map.set(s.id, s.name);
    }
    return map;
  }, [subs]);

  const activeSubs = subs.filter((s) => s.status === 'active');
  const pastSubs = subs.filter((s) => s.status !== 'active');
  const insights = insightsQuery.data;

  return (
    <div className="space-y-8">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h2 className="text-xl font-semibold text-white">Subscriptions</h2>
          <p className="text-sm text-slate-400">
            Track single &amp; bundled plans, dated price periods, cost per observed hour,
            and constraint-aware rotation options.
          </p>
        </div>

        <button
          type="button"
          data-testid="add-subscription-button"
          disabled={offline}
          title={offline ? OFFLINE_MESSAGE : undefined}
          onClick={() => setShowCreateModal(true)}
          className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-medium text-slate-950 transition hover:bg-sky-400 disabled:opacity-60"
        >
          + Add subscription
        </button>
      </div>

      {/* Controls */}
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-slate-800 bg-slate-900/60 px-4 py-3 text-xs">
        <div className="flex items-center gap-2">
          <span className="text-slate-400">Scope:</span>
          <button
            type="button"
            onClick={() => setScope('household')}
            className={`rounded-md px-2.5 py-1 font-medium ${
              scope === 'household'
                ? 'bg-sky-500/20 text-sky-300 ring-1 ring-sky-400/40'
                : 'text-slate-300 hover:bg-slate-800'
            }`}
          >
            Household
          </button>
          {activeProfileId && (
            <button
              type="button"
              onClick={() => setScope('profile')}
              className={`rounded-md px-2.5 py-1 font-medium ${
                scope === 'profile'
                  ? 'bg-sky-500/20 text-sky-300 ring-1 ring-sky-400/40'
                  : 'text-slate-300 hover:bg-slate-800'
              }`}
            >
              Active profile
            </button>
          )}
        </div>

        <div className="flex items-center gap-2">
          <span className="text-slate-400">Window:</span>
          {[30, 90, 365].map((days) => (
            <button
              key={days}
              type="button"
              onClick={() => setWindowDays(days)}
              className={`rounded-md px-2.5 py-1 font-medium ${
                windowDays === days
                  ? 'bg-sky-500/20 text-sky-300 ring-1 ring-sky-400/40'
                  : 'text-slate-300 hover:bg-slate-800'
              }`}
            >
              {days}d
            </button>
          ))}
        </div>

        <label className="ml-auto flex items-center gap-2 text-slate-300">
          <span className="text-slate-400">Rotation target:</span>
          <select
            aria-label="Rotation coverage target"
            value={String(coverageTarget)}
            onChange={(e) => setCoverageTarget(Number(e.target.value))}
            className="rounded-md border border-slate-700 bg-slate-950 px-2 py-1 text-xs text-white"
          >
            <option value="0.6">60% watchlist</option>
            <option value="0.8">80% watchlist</option>
            <option value="0.9">90% watchlist</option>
            <option value="1">100% watchlist</option>
          </select>
        </label>
      </div>

      {offline && !subsQuery.data && (
        <p className="text-sm text-slate-400">Subscriptions have not been cached. Open this view when Media Hub reconnects.</p>
      )}
      {!offline && subsQuery.isError && !subsQuery.data && (
        <ErrorAlert
          message={errorMessage(subsQuery.error, 'Failed to load subscriptions.')}
        />
      )}
      {!offline && insightsQuery.isError && !insightsQuery.data && (
        <ErrorAlert
          message={errorMessage(
            insightsQuery.error,
            'Failed to load subscription insights.',
          )}
        />
      )}

      {/* Summary KPI cards */}
      {insights && (
        <section
          aria-label="Spend summary"
          className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4"
        >
          <div
            data-testid="kpi-monthly-spend"
            className="rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
          >
            <p className="text-xs text-slate-400">Monthly equivalent spend</p>
            <p className="mt-1 text-2xl font-semibold text-white">
              {formatMoneyMinor(
                insights.monthly_equivalent_minor,
                insights.reporting_currency,
              )}
            </p>
            <p className="mt-1 text-xs text-slate-400">
              {insights.active_subscription_count} active plan
              {insights.active_subscription_count === 1 ? '' : 's'}
            </p>
          </div>

          <div
            data-testid="kpi-window-cost"
            className="rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
          >
            <p className="text-xs text-slate-400">
              Historical window ({insights.window_days}d)
            </p>
            <p className="mt-1 text-2xl font-semibold text-white">
              {formatMoneyMinor(
                insights.window_cost_minor,
                insights.reporting_currency,
              )}
            </p>
            <p className="mt-1 text-xs text-slate-400">
              {insights.window_start} → {insights.window_end}
            </p>
          </div>

          <div
            data-testid="kpi-value-metric"
            className="rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
          >
            <p className="text-xs text-slate-400">
              {insights.metric_mode === 'cost_per_hour'
                ? 'Cost per observed hour'
                : 'Utilization proxy'}
            </p>
            <p className="mt-1 text-2xl font-semibold text-white">
              {insights.metric_mode === 'cost_per_hour' &&
              insights.cost_per_hour_minor !== undefined
                ? `${formatMoneyMinor(insights.cost_per_hour_minor, insights.reporting_currency)}/hr`
                : `${insights.total_watch_events} events`}
            </p>
            <p className="mt-1 text-xs text-slate-400">
              {insights.total_distinct_titles_watched} titles ·{' '}
              {insights.duration_coverage_pct.toFixed(0)}% duration coverage
            </p>
          </div>

          <div
            data-testid="kpi-watchlist-coverage"
            className="rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
          >
            <p className="text-xs text-slate-400">Watchlist coverage</p>
            <p className="mt-1 text-2xl font-semibold text-white">
              {insights.watchlist_coverage_pct.toFixed(0)}%
            </p>
            <p className="mt-1 text-xs text-slate-400">
              {insights.covered_desired_title_count} of {insights.desired_title_count}{' '}
              desired titles
            </p>
          </div>
        </section>
      )}

      {/* Active & Past Plans */}
      <section aria-labelledby="plans-heading" className="space-y-3">
        <h3 id="plans-heading" className="text-base font-semibold text-white">
          Active plans ({activeSubs.length})
        </h3>
        {activeSubs.length === 0 ? (
          <p
            data-testid="subscriptions-empty"
            className="rounded-xl border border-dashed border-slate-700 px-4 py-6 text-sm text-slate-400"
          >
            No active subscriptions yet. Add a single-service or bundled plan to track
            spend, renewals, and rotation options.
          </p>
        ) : (
          <ul className="grid gap-4 md:grid-cols-2">
            {activeSubs.map((sub) => (
              <li
                key={sub.id}
                data-testid="subscription-card"
                className="rounded-2xl border border-slate-800 bg-slate-900/60 p-4 space-y-3"
              >
                <div className="flex items-start justify-between gap-3">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <h4 className="text-base font-semibold text-white">{sub.name}</h4>
                      <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-xs font-medium text-emerald-300">
                        {sub.status}
                      </span>
                      {sub.plan_tier === 'free' && (
                        <span className="rounded-full bg-sky-500/15 px-2 py-0.5 text-xs font-medium text-sky-300">
                          Free tier
                        </span>
                      )}
                      {sub.must_keep && (
                        <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-xs font-medium text-amber-300">
                          Must keep
                        </span>
                      )}
                      {sub.commitment_until && (
                        <span className="rounded-full bg-violet-500/15 px-2 py-0.5 text-xs font-medium text-violet-300">
                          Locked until {sub.commitment_until}
                        </span>
                      )}
                    </div>
                    <p className="mt-1 text-xs text-slate-400">
                      {sub.billing_interval}
                      {sub.next_renewal_on ? ` · renews ${sub.next_renewal_on}` : ''}
                    </p>
                  </div>
                  <div className="text-right">
                    <p className="text-base font-semibold text-white">
                      {formatMoneyMinor(
                        sub.monthly_equivalent_minor,
                        sub.reporting_currency,
                      )}
                      <span className="text-xs font-normal text-slate-400">/mo</span>
                    </p>
                    <button
                      type="button"
                      disabled={offline}
                      title={offline ? OFFLINE_MESSAGE : undefined}
                      onClick={() => setEditingSub(sub)}
                      className="mt-1 rounded-md border border-slate-700 px-2.5 py-1 text-xs text-slate-200 hover:border-sky-400/50 hover:text-sky-200"
                    >
                      Edit / price change
                    </button>
                  </div>
                </div>

                {/* Entitled providers */}
                <div className="flex flex-wrap gap-1.5">
                  {(sub.entitlements ?? []).map((ent) => (
                    <span
                      key={ent.provider_id}
                      className="rounded-lg border border-slate-700 bg-slate-950/70 px-2 py-0.5 text-xs text-slate-200"
                    >
                      {ent.provider_name}
                      {ent.plan_tier ? ` (${ent.plan_tier})` : ''}
                      {(sub.entitlements ?? []).length > 1
                        ? ` · wt ${ent.cost_weight}`
                        : ''}
                    </span>
                  ))}
                </div>

                {/* Dated price periods */}
                <div className="border-t border-slate-800 pt-2 text-xs text-slate-400 space-y-1">
                  <p className="font-medium text-slate-300">Price history</p>
                  {(sub.price_periods ?? []).map((pp) => (
                    <div key={pp.id} className="flex items-center justify-between">
                      <span>
                        {pp.effective_from} → {pp.effective_to || 'present'}
                      </span>
                      <span className="text-slate-200">
                        {formatMoneyMinor(pp.amount_minor, pp.currency)}
                        {pp.currency !== sub.reporting_currency
                          ? ` (FX ${pp.reporting_fx_rate})`
                          : ''}
                      </span>
                    </div>
                  ))}
                </div>
              </li>
            ))}
          </ul>
        )}

        {pastSubs.length > 0 && (
          <div className="pt-2 space-y-2">
            <h4 className="text-sm font-medium text-slate-300">
              Past / paused plans ({pastSubs.length})
            </h4>
            <ul className="space-y-2">
              {pastSubs.map((sub) => (
                <li
                  key={sub.id}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-900/40 px-4 py-3 text-sm"
                >
                  <div>
                    <span className="font-medium text-slate-200">{sub.name}</span>
                    <span className="ml-2 rounded-full bg-slate-800 px-2 py-0.5 text-xs text-slate-400">
                      {sub.status}
                    </span>
                    <span className="ml-2 text-xs text-slate-400">
                      {sub.started_on} → {sub.ended_on || 'open'}
                    </span>
                  </div>
                  <button
                    type="button"
                    disabled={offline}
                    title={offline ? OFFLINE_MESSAGE : undefined}
                    onClick={() => setEditingSub(sub)}
                    className="rounded-md border border-slate-700 px-2.5 py-1 text-xs text-slate-300 hover:text-white"
                  >
                    Edit
                  </button>
                </li>
              ))}
            </ul>
          </div>
        )}
      </section>

      {/* Per-provider spend & value breakdown */}
      {insights && (insights.providers ?? []).length > 0 && (
        <section aria-labelledby="provider-breakdown-heading" className="space-y-3">
          <h3
            id="provider-breakdown-heading"
            className="text-base font-semibold text-white"
          >
            Provider spend &amp; value breakdown
          </h3>
          <div className="overflow-x-auto rounded-2xl border border-slate-800 bg-slate-900/60">
            <table className="w-full text-left text-sm">
              <thead className="border-b border-slate-800 text-xs text-slate-400">
                <tr>
                  <th className="px-4 py-3">Provider</th>
                  <th className="px-4 py-3">Allocated / mo</th>
                  <th className="px-4 py-3">Window cost</th>
                  <th className="px-4 py-3">Usage</th>
                  <th className="px-4 py-3">Cost / hr or proxy</th>
                  <th className="px-4 py-3">Watchlist coverage</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800 text-slate-200">
                {(insights.providers ?? []).map((p) => (
                  <tr key={p.provider_id} data-testid="provider-insight-row">
                    <td className="px-4 py-3 font-medium text-white">
                      {p.provider_name}
                    </td>
                    <td className="px-4 py-3">
                      {formatMoneyMinor(
                        p.monthly_equivalent_minor,
                        insights.reporting_currency,
                      )}
                    </td>
                    <td className="px-4 py-3">
                      {formatMoneyMinor(
                        p.window_cost_minor,
                        insights.reporting_currency,
                      )}
                    </td>
                    <td className="px-4 py-3 text-xs text-slate-300">
                      {p.watch_event_count} events · {p.distinct_titles_watched} titles ·{' '}
                      {formatHours(p.observed_seconds)}
                    </td>
                    <td className="px-4 py-3 text-xs">
                      {p.metric_mode === 'cost_per_hour' &&
                      p.cost_per_hour_minor !== undefined ? (
                        <span className="font-medium text-emerald-300">
                          {formatMoneyMinor(
                            p.cost_per_hour_minor,
                            insights.reporting_currency,
                          )}
                          /hr
                        </span>
                      ) : (
                        <span className="text-amber-300">
                          Proxy ({p.duration_coverage_pct.toFixed(0)}% duration)
                        </span>
                      )}
                    </td>
                    <td className="px-4 py-3 text-xs text-slate-300">
                      {p.watchlist_covered_count} titles (
                      {p.watchlist_coverage_pct.toFixed(0)}%)
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}

      {/* Constraint-aware 2^k Rotation Planner */}
      {insights && (
        <section
          aria-labelledby="rotation-heading"
          data-testid="rotation-planner"
          className="space-y-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 id="rotation-heading" className="text-base font-semibold text-white">
                Constraint-aware rotation planner
              </h3>
              <p className="text-xs text-slate-400">
                Exact 2^k evaluation over {insights.rotation.evaluated_rotatable_count}{' '}
                rotatable plan
                {insights.rotation.evaluated_rotatable_count === 1 ? '' : 's'} · honors
                must-keep, commitment lock-ins, and atomic bundles.
              </p>
            </div>
            <span className="rounded-full border border-slate-700 px-3 py-1 text-xs text-slate-300">
              Target: {insights.rotation.target_coverage_pct.toFixed(0)}% watchlist
              coverage
            </span>
          </div>

          <div className="grid gap-3 md:grid-cols-3">
            {(insights.rotation.options ?? []).map((opt, idx) => (
              <div
                key={idx}
                data-testid="rotation-option"
                className={`rounded-xl border p-4 space-y-2 ${
                  idx === 0
                    ? 'border-sky-400/50 bg-sky-500/10'
                    : 'border-slate-800 bg-slate-950/60'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-sky-300">
                    {opt.label}
                  </span>
                  {opt.monthly_savings_minor > 0 && (
                    <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-xs font-medium text-emerald-300">
                      Save{' '}
                      {formatMoneyMinor(
                        opt.monthly_savings_minor,
                        insights.reporting_currency,
                      )}
                      /mo
                    </span>
                  )}
                </div>
                <p className="text-lg font-semibold text-white">
                  {formatMoneyMinor(
                    opt.monthly_equivalent_minor,
                    insights.reporting_currency,
                  )}
                  <span className="text-xs font-normal text-slate-400">/mo</span>
                </p>
                <p className="text-xs text-slate-300">
                  Covers {opt.covered_desired_title_count} titles (
                  {opt.watchlist_coverage_pct.toFixed(0)}%)
                </p>
                <div className="space-y-1 pt-1 text-xs">
                  <p className="text-slate-300">
                    <span className="text-slate-400">Keep: </span>
                    {(opt.keep_subscription_ids ?? []).length > 0
                      ? (opt.keep_subscription_ids ?? [])
                          .map((id) => subNameById.get(id) ?? id)
                          .join(', ')
                      : 'None'}
                  </p>
                  <p className="text-slate-300">
                    <span className="text-slate-400">Pause: </span>
                    {(opt.pause_subscription_ids ?? []).length > 0
                      ? (opt.pause_subscription_ids ?? [])
                          .map((id) => subNameById.get(id) ?? id)
                          .join(', ')
                      : 'None'}
                  </p>
                </div>
              </div>
            ))}
          </div>

          <div
            data-testid="rotation-disclaimers"
            className="rounded-xl border border-amber-500/30 bg-amber-500/10 p-3.5 text-xs text-amber-200 space-y-1"
          >
            <p className="font-semibold text-amber-100">
              Stale-data, sunk-cost &amp; manual-action disclaimers
            </p>
            <ul className="list-disc pl-4 space-y-0.5">
              {(insights.rotation.disclaimers ?? []).map((d, i) => (
                <li key={i}>{d}</li>
              ))}
            </ul>
          </div>
        </section>
      )}

      {showCreateModal && (
        <SubscriptionFormModal
          providers={providers}
          reportingCurrency={reportingCurrency}
          onClose={() => setShowCreateModal(false)}
          onSaved={invalidateAll}
        />
      )}

      {editingSub && (
        <SubscriptionFormModal
          providers={providers}
          reportingCurrency={reportingCurrency}
          initial={editingSub}
          onClose={() => setEditingSub(null)}
          onSaved={invalidateAll}
        />
      )}
    </div>
  );
}
