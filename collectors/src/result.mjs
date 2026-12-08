const observedURL = (raw, fallback) => {
  try {
    const url = new URL(raw);
    if (url.protocol === 'https:' || url.protocol === 'http:') {
      // No credentials, sign-in tokens, queries, or fragments in results.
      return url.origin + url.pathname;
    }
  } catch { /* A new or failed tab may still be about:blank. */ }
  return fallback;
};

const maxItems = (input) => Number.isSafeInteger(input.max_items) && input.max_items > 0 ?
  Math.min(input.max_items, 500) : 500;

function calendarDate(raw, style) {
  let year, month, day;
  const iso = raw.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  const korean = (style === 'ko') && raw.match(/^(\d{2}|\d{4})\.\s*(\d{1,2})\.\s*(\d{1,2})\.$/);
  const slash = (style === 'dmy' || style === 'mdy') && raw.match(/^(\d{1,2})\/(\d{1,2})\/(\d{2}|\d{4})$/);
  const english = raw.match(/^([A-Za-z]+) (\d{1,2}), (\d{4})$/);
  if (iso || korean) {
    [, year, month, day] = (iso || korean).map(Number);
    if (year < 100) year += 2000;
  } else if (slash) {
    [, month, day, year] = slash.map(Number);
    if (style === 'dmy') [month, day] = [day, month];
    if (year < 100) year += 2000;
  } else if (english) {
    const months = 'january february march april may june july august september october november december'.split(' ');
    month = months.findIndex((name) => name === english[1].toLowerCase() || name.slice(0, 3) === english[1].toLowerCase()) + 1;
    [, , day, year] = english.map(Number);
  } else {
    return '';
  }
  if (year < 1900 || year > 9999 || month < 1 || month > 12 || day < 1 || day > 31) return '';
  const date = new Date(Date.UTC(year, month - 1, day));
  return date.getUTCMonth() === month - 1 ? date.toISOString().slice(0, 10) : '';
}

const trimProfileName = (value) => String(value || '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
const normalizeProfileName = (value) => trimProfileName(value).normalize('NFC');

function sameProfileName(a, b) {
  const na = normalizeProfileName(a);
  const nb = normalizeProfileName(b);
  if (!na || !nb) return false;
  // Unicode-aware regex matching uses simple case folding, like Go's strings.EqualFold.
  const literal = na.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return new RegExp('^' + literal + '$', 'iu').test(nb);
}

function targetName(input) {
  const explicit = normalizeProfileName(input.target_profile_name);
  if (explicit) return explicit;
  const key = trimProfileName(input.provider_profile_key);
  return key.startsWith('name:') ? key.slice(5) : normalizeProfileName(input.profileName);
}

function observedProfileKey(snapshot, input) {
  const id = snapshot.profileKey?.trim();
  if (id) return 'id:' + id;
  const name = normalizeProfileName(snapshot.profile);
  const expected = trimProfileName(input.provider_profile_key);
  // The identity still refers to the stored row if only its encoding differs.
  if (name && expected.startsWith('name:') && expected.slice(5).normalize('NFC') === name) return expected;
  return 'name:' + name;
}

function profileIssue(snapshot, input, requireRoster = false) {
  const name = normalizeProfileName(snapshot.profile);
  const explicitTarget = normalizeProfileName(input.target_profile_name);
  const expectedName = targetName(input);
  const observedKey = snapshot.profileKey || '';
  const key = trimProfileName(input.provider_profile_key);
  const options = snapshot.options || [];
  const matching = (candidate) => options.filter((option) => sameProfileName(option.name, candidate));
  const duplicate = (candidate) => candidate && (matching(candidate).length > 1 ||
    (sameProfileName(candidate, name) && matching(candidate).some((option) =>
      !option.selected && (!observedKey || observedKey !== option.key))));
  if (snapshot.profileAmbiguous || duplicate(expectedName) || duplicate(name) ||
      (observedKey && options.some((option) => option.key === observedKey && !sameProfileName(option.name, name)))) {
    return 'ambiguous_profile';
  }
  if (explicitTarget) {
    const targetMatches = matching(explicitTarget);
    if (!name || !sameProfileName(explicitTarget, name)) {
      if (targetMatches.length === 1 && targetMatches[0].locked) return 'target_profile_locked';
      if (!name) {
        return snapshot.profileRoster && targetMatches.length === 0 ? 'target_profile_not_found' : 'provider_profile_unverified';
      }
      return 'profile_identity_mismatch';
    }
  } else if (!name || (expectedName && !sameProfileName(expectedName, name))) {
    return 'provider_profile_unverified';
  }
  const observed = observedProfileKey(snapshot, input);
  const legacyNameUpgrade = key.startsWith('name:') && observed.startsWith('id:') && sameProfileName(key.slice(5), name);
  if (key && key !== observed && !legacyNameUpgrade) return 'profile_identity_mismatch';
  if (requireRoster && !snapshot.profileRoster) return 'provider_profile_unverified';
  return '';
}

export function collectionResult(snapshot, input, url, fallback, now, reason) {
  const result = {
    status: 'failed', records: [], observed_at: now,
    assertion: {
      authenticated_marker_seen: !!snapshot.authenticated && !snapshot.signedOut && !snapshot.blocked,
      empty_state_sentinel_seen: false,
      observed_url: observedURL(url, fallback),
    },
  };
  const fail = (warning) => ({ ...result, warnings: [warning] });
  if (snapshot.signedOut) return { ...result, status: 'auth_required' };
  if (reason) return fail(reason);
  if (snapshot.blocked) return fail('provider_page_blocked');
  if (!result.assertion.authenticated_marker_seen) return fail('authenticated_marker_missing');
  const name = normalizeProfileName(snapshot.profile);
  const identityIssue = profileIssue(snapshot, input);
  if (identityIssue) return fail(identityIssue);
  if (!Array.isArray(snapshot.rows) || snapshot.rows.some((row) => !row || !row.title || row.title.length > 1000)) {
    return fail('provider_selectors_changed');
  }
  if (snapshot.empty && snapshot.rows.length) return fail('conflicting_empty_state');
  if (!snapshot.rows.length && !snapshot.empty) {
    return fail(input.capability === 'watchlist' ? 'empty_dom_circuit_breaker' : 'unexpected_empty_state');
  }
  const profileKey = observedProfileKey(snapshot, input);
  const records = [];
  const keys = new Map();
  let filtered = false;
  for (const row of snapshot.rows) {
    if (input.capability === 'history') {
      const date = calendarDate(row.watched_date, snapshot.dateStyle);
      if (!date) return fail('unsupported_history_date');
      if (input.since && date < input.since.slice(0, 10)) {
        filtered = true;
        continue;
      }
      // Provider item IDs identify content, not individual viewings.
      const key = date + ':' + row.external_event_key;
      const occurrence = keys.get(key) || 0;
      keys.set(key, occurrence + 1);
      records.push({ ...row, watched_date: date, external_event_key: key + ':' + occurrence });
    } else {
      const key = row.external_item_key || row.external_episode_id || row.external_title_id;
      if (!keys.has(key)) records.push(row);
      keys.set(key, true);
    }
  }
  const historyCap = input.capability === 'history' && snapshot.rows.length >= maxItems(input);
  const unverifiedWatchlist = input.capability === 'watchlist' && profileKey.startsWith('name:');
  const warnings = [];
  if (snapshot.partial || snapshot.more || records.length > maxItems(input) || filtered || historyCap) {
    warnings.push(input.capability === 'watchlist' ?
      'incomplete_watchlist_snapshot' : historyCap ? 'recent_history_cap_reached' : 'incomplete_provider_snapshot');
  }
  if (unverifiedWatchlist) warnings.push('unverified_profile_identity');
  return {
    ...result, status: warnings.length ? 'partial' : 'complete',
    records: records.slice(0, maxItems(input)),
    provider_profile: { external_profile_key: profileKey, display_name: name, is_kids: false },
    assertion: { ...result.assertion, empty_state_sentinel_seen: !!snapshot.empty },
    ...(warnings.length ? { warnings } : {}),
  };
}
