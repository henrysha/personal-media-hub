export const provider = {
  home: 'https://www.amazon.com/gp/video/storefront',
  targets: {
    history: 'https://www.amazon.com/gp/video/settings/watch-history',
    watchlist: 'https://www.amazon.com/gp/video/mystuff/watchlist',
  },
};

export function inspectPage({ capability }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const text = (el) => el?.textContent.trim() || '';
  const account = q('[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]');
  const signedOut = /^\/ap\/signin(?:\/|$)/.test(location.pathname) || !!q('input[name="email"]');
  const blocked = !!q('form[action*="validateCaptcha"], #captchacharacters');
  const genericAccountLabel = /^(?:Profiles?,\s*Settings,\s*and\s*Account|Account\s*(?:&|and)\s*(?:Profiles?|Settings)|Profile|Account)$/i;
  const cleanLabel = (raw) => {
    const value = (raw || '').trim();
    return !value || genericAccountLabel.test(value) ? '' : value;
  };
  const activeProfileNames = account ? [...new Set(
    all('[data-testid^="active-profile-"]', account)
      .map((el) => (el.getAttribute('data-testid') || '').slice('active-profile-'.length).trim())
      .filter(Boolean),
  )] : [];
  const profileAmbiguous = activeProfileNames.length > 1;
  const profile = profileAmbiguous ? '' :
    (activeProfileNames[0] || cleanLabel(text(account)) || cleanLabel(account?.getAttribute('aria-label')));
  const page = {
    signedOut,
    blocked,
    authenticated: !!account,
    profile,
    profileKey: account?.getAttribute('data-profile-id') || '',
    profileAmbiguous,
  };
  if (signedOut || blocked) return page;
  const asin = (link) => link?.href.match(/^https:\/\/www\.amazon\.com\/gp\/video\/detail\/([A-Z0-9]+)(?:[/?#]|$)/i)?.[1];

  if (capability === 'history' && /^\/gp\/video\/settings\/watch-history\/?$/.test(location.pathname)) {
    page.rows = all('[data-automation-id="watch-history"] [data-testid="activity-history-items"] li[data-automation-id^="wh-item-"]').map((el) => {
      const gti = el.getAttribute('data-automation-id').match(/^wh-item-(amzn1\.dv\.gti\.[\da-f-]+)$/i)?.[1];
      const link = all('a[href*="/gp/video/detail/"]', el).find((a) => text(a)) || q('a[href*="/gp/video/detail/"]', el);
      const date = text(q(':scope > [data-automation-id^="wh-date-"]', el.parentElement.parentElement));
      const id = asin(link);
      return gti && id && text(link) && date ? {
        title: text(link), external_title_id: id,
        external_event_key: gti, watched_date: date,
      } : null;
    });
  }
  if (capability === 'watchlist' && /^\/gp\/video\/mystuff\/watchlist\/?$/.test(location.pathname)) {
    // A populated grid does not establish that lazy loading is complete.
    page.partial = true;
    page.rows = all('[data-testid="watchlist-grid"] [data-testid="card"], [data-testid="grid-container"] [data-testid="card"]').map((el) => {
      const id = asin(q('a[href*="/gp/video/detail/"]', el));
      const title = el.getAttribute('data-card-title')?.trim();
      const type = el.getAttribute('data-card-entity-type');
      return id && title && /^(?:TV Show|Movie)$/i.test(type || '') ?
        { title, external_title_id: id, external_item_key: id } : null;
    });
  }
  return page;
}
