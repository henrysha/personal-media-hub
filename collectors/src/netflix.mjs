export const provider = {
  home: 'https://www.netflix.com/browse',
  targets: {
    history: 'https://www.netflix.com/viewingactivity',
    progress: 'https://www.netflix.com/browse/my-list',
    watchlist: 'https://www.netflix.com/browse/my-list',
  },
  profileMenu: '[data-uia="navigation+profile-menu+trigger"]',
  profileOptions: 'button[data-uia^="profile-selector+tile-"], [data-uia="navigation+profile-menu"] a[href*="SwitchProfile"], [data-uia="navigation+profile-menu"] button[data-uia^="navigation+profile-menu+switch-profile-"]',
  atomicProfileSelection: true,
  more: 'button[data-uia="viewing-activity-page+show-more-btn"]:not([disabled])',
};

export function inspectPage({ capability, profileOptions, profileSelection }) {
  const profileTrigger = '[data-uia="navigation+profile-menu+trigger"]';
  const activity = '[data-uia="viewing-activity-page+list-item+action-list"]';
  const manage = '[data-uia="profile-gate-screen+manage"]';
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const title = (el) => el?.textContent.trim() || '';
  // The page realm cannot close over result.mjs. Keep the same NFC and simple case-folding rules.
  const trimProfileName = (value) => String(value || '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
  const normalizeProfileName = (value) => trimProfileName(value).normalize('NFC');
  const sameProfileName = (a, b) => {
    const na = normalizeProfileName(a);
    const nb = normalizeProfileName(b);
    if (!na || !nb) return false;
    const literal = na.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return new RegExp('^' + literal + '$', 'iu').test(nb);
  };
  const history = capability === 'history';
  const isGate = !!q(manage);
  const trigger = q(profileTrigger);
  const avatar = trigger && q('img', trigger);
  const viewedSubtitle = q('[data-uia="viewing-activity-page+header+nested-page-nav+title+TitleBlock+Subtitle"]');
  const viewedProfile = trimProfileName(viewedSubtitle?.textContent)
    .replace(/\s*님$/, '')
    .replace(/^For\s+/i, '');
  const profile = isGate ? '' : trimProfileName(avatar?.getAttribute('alt')) || (history ? viewedProfile : '');
  const optionName = (el) => {
    const imgAlt = trimProfileName(q('img', el)?.getAttribute('alt'));
    if (imgAlt) return imgAlt;
    const directSpan = el.querySelector(':scope > span');
    return trimProfileName((directSpan || el).textContent);
  };
  const isLockedOption = (el) => {
    if (el.matches('[data-locked="true"], [data-is-locked="true"], [data-pin-locked="true"]')) return true;
    const lockSelector = '[data-uia*="lock" i], [data-icon*="lock" i], [data-name*="lock" i], ' +
      '[class*="lock" i], [aria-label*="lock" i], [aria-label*="pin" i], [aria-label*="잠금"], ' +
      'svg[aria-label*="lock" i], svg[aria-label*="잠금"]';
    const item = el.closest('li');
    const scope = item && all(profileOptions, item).length === 1 ? item : el;
    if (q(lockSelector, scope)) return true;
    if (all('svg title', scope).some((t) => /lock|pin|잠금/i.test(title(t)))) return true;
    return /\b(?:locked|pin\s*protected)\b|잠금/i.test(el.getAttribute('aria-label') || '');
  };
  const elements = all(profileOptions);
  const options = elements.map((el, index) => ({
    index,
    name: optionName(el),
    key: el.getAttribute('data-profile-guid') ||
      el.getAttribute('data-uia')?.match(/^(?:profile-selector\+tile-|navigation\+profile-menu\+switch-profile-)([\w-]+)$/)?.[1] ||
      (el.tagName === 'A' && URL.canParse(el.href) && new URL(el.href).searchParams.get('switchProfileGuid')) || '',
    selected: el.getAttribute('aria-current') === 'true' || el.getAttribute('aria-selected') === 'true',
    locked: isLockedOption(el),
  }));
  const selected = options.filter((option) => option.selected);
  const triggerKey = trigger?.getAttribute('data-profile-guid')?.trim() || '';
  const avatarKey = avatar?.getAttribute('data-profile-guid')?.trim() || '';
  const transferKeys = all('[data-uia="navigation+profile-menu"] a[data-uia="navigation+profile-menu+transfer-profile"]')
    .map((link) => {
      const linkURL = URL.canParse(link.href) ? new URL(link.href) : null;
      return (linkURL && linkURL.origin === location.origin &&
        linkURL.pathname.match(/^\/account\/profile\/transfer\/([\w-]+)(?:\/|$)/)?.[1]) || '';
    })
    .filter(Boolean);
  const reactUser = typeof window !== 'undefined' ? window.netflix?.reactContext?.models?.userInfo?.data : null;
  const reactKey = typeof reactUser?.guid === 'string' && /^[\w-]+$/.test(reactUser.guid) &&
    sameProfileName(reactUser?.name, profile) ? reactUser.guid : '';
  const candidateKeys = [...new Set([
    triggerKey,
    avatarKey,
    ...transferKeys,
    ...selected.map((option) => option.key),
    reactKey,
  ].filter(Boolean))];
  const resolvedKey = candidateKeys.length === 1 ? candidateKeys[0] : '';
  const keyConflict = candidateKeys.length > 1 ||
    (!!resolvedKey && options.some((option) => !option.selected && option.key === resolvedKey));
  const signedOut = /^\/(?:[a-z]{2}(?:-[a-z]{2})?\/)?(?:login|logout|signup)(?:\/|$)/i.test(location.pathname) ||
    !!q('input[type="password"]') ||
    (location.pathname === '/' && !q(profileTrigger) && !isGate);

  const authenticated = !isGate && (!!q(profileTrigger) ||
    (!history && !!q('[data-uia="my-netflix"]')) || (history && !!q('h1') && (!!q(activity) || !!viewedSubtitle)));
  const expected = history ? /^\/(?:viewingactivity|settings\/viewed)(?:\/|$)/ :
    capability === 'watchlist' ? /^\/browse\/my-list\/?$/ : /^\/(?:browse(?:\/my-list)?|my-netflix)\/?$/;
  const profileKey = isGate || keyConflict ? '' : resolvedKey;
  const profileAmbiguous = selected.length > 1 || (!isGate && (keyConflict || !!(selected[0] &&
    !sameProfileName(selected[0].name, profile))));
  const noProfileMenu = history && !trigger && !!viewedSubtitle;
  const page = { signedOut, authenticated, profile, profileKey, profileAmbiguous, gate: isGate, options,
    noProfileMenu,
    profileRoster: isGate || !!q('[data-uia="navigation+profile-menu"]') && options.length > 0 };
  if (profileSelection) {
    const refused = (reason) => ({ clicked: false, reason });
    if (location.origin !== profileSelection.origin) return refused('unexpected_provider_origin');
    if (signedOut || !page.profileRoster || (!isGate && !authenticated)) return refused('provider_profile_unverified');
    const name = profileSelection.name;
    const matches = options.filter((option) => name
      ? sameProfileName(option.name, name)
      : profileSelection.key && option.key === profileSelection.key);
    if (profileAmbiguous || matches.length > 1) return refused('ambiguous_profile');
    if (matches.length === 0) return refused('target_profile_not_found');
    const [match] = matches;
    if (profileSelection.key && match.key !== profileSelection.key) return refused('profile_identity_mismatch');
    if (match.locked) return refused('target_profile_locked');
    const element = elements[match.index];
    if (element.matches(':disabled, [aria-disabled="true"]') ||
        (element.tagName === 'A' && element.origin !== location.origin)) return refused('provider_profile_unverified');
    // Re-read and click in the same browser task so hydration cannot retarget the click.
    element.click();
    return { clicked: true, key: match.key, name: match.name };
  }
  if (signedOut || isGate || !expected.test(location.pathname)) return page;

  if (history) {
    page.rows = all(activity).map((el) => {
      const link = q('a[href*="/title/"]', el);
      const id = link?.href.match(/^https:\/\/www\.netflix\.com\/title\/(\d+)(?:[/?#]|$)/)?.[1];
      const rawTitle = title(link) ||
        (id && link?.matches('[data-uia="viewing-activity-page+list-item+description+title-link"]') ? 'Netflix Title ' + id : '');
      const episode = rawTitle.match(/^(.+):\s*(?:Season\s+\d+|시즌\s*\d+|Limited Series|Part\s+\d+):\s*".+"$/i);
      const desc = q('[data-uia="viewing-activity-page+list-item+description"]', el);
      const date = title(q('.date', el)) ||
        (desc ? all('span', desc).map(title).find((t) => /^\d{1,4}[./-]\s*\d{1,2}[./-]\s*\d{1,4}\.?$/.test(t)) || '' : '');
      if (!rawTitle || !id || !date) return null;
      return {
        title: episode?.[1] || rawTitle,
        ...(episode ? { external_episode_id: id } : { external_title_id: id }),
        external_event_key: 'title:' + id,
        watched_date: date,
      };
    });
    page.dateStyle = /^ko\b/i.test(document.documentElement.lang) ? 'ko' :
      /^en-(?:GB|AU|NZ|IE)\b/i.test(document.documentElement.lang) ? 'dmy' :
      /^en(?:-US)?$/i.test(document.documentElement.lang) ? 'mdy' : '';
    page.more = !!q('button[data-uia="viewing-activity-page+show-more-btn"]');
    return page;
  }

  const watchlist = capability === 'watchlist';
  const card = watchlist ? 'standard-card' : 'progress-card';
  const heading = watchlist ? /^(?:My List|내가 찜한 리스트)$/i :
    /^(?:Continue Watching(?: for .+)?|(?:.+?\s*님이\s*)?시청 중인 콘텐츠)$/i;
  const scope = all('[data-uia^="carousel-row-section-"]').find((section) =>
    all('h1,h2,h3,h4', section).some((el) => heading.test(title(el))));
  page.rows = (scope ? all('[data-uia="' + card + '"]', scope) : []).map((el) => {
    const link = el.tagName === 'A' && URL.canParse(el.href) && new URL(el.href);
    const id = link && link.origin === location.origin && link.pathname === '/browse' && link.searchParams.get('jbv');
    const name = el.getAttribute('aria-label')?.trim();
    if (!/^\d+$/.test(id || '') || !name) return null;
    return { title: name, external_title_id: id, ...(watchlist ? { external_item_key: id } : {}) };
  });
  // The My Netflix carousel can virtualize cards. Its membership is additive.
  page.partial = watchlist;
  return page;
}
