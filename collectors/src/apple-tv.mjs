export const provider = {
  home: 'https://tv.apple.com/',
  targets: { progress: 'https://tv.apple.com/', watchlist: 'https://tv.apple.com/' },
  profileMenu: '[data-testid="popover-menu-trigger"]',
  openMenuForAuth: true,
};

export function inspectPage({ capability }) {
  const q = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => [...root.querySelectorAll(selector)];
  const text = (el) => el?.textContent.trim() || '';
  const auth = q('[data-testid="auth-content"]');
  const avatar = auth && q('[data-testid="menu-avatar"]', auth);
  const signOut = q('[data-testid="popover-menu-item-signout"]');
  const signedOut = /\/(?:signin|sign-in|login)(?:\/|$)/.test(location.pathname) ||
    all('button, a', auth || document).some((el) => /^sign in$/i.test(el.getAttribute('aria-label') || text(el)));
  const rawProfileItems = all('[data-testid^="popover-menu-item-menu-item-"]', auth || document).map((el, index) => {
    const btn = q('[data-testid="popover-menu-item-button"], button', el);
    const id = el.getAttribute('data-testid')?.match(/^popover-menu-item-menu-item-([a-z0-9-]+)$/i)?.[1] || '';
    const name = text(q('.menu-item__label--primary', el)) || text(btn) || btn?.getAttribute('aria-label')?.trim() || text(el);
    const selected = !!(
      q('.menu-item__active, svg.checkmark-circle-fill-custom', el) ||
      el.matches('[aria-checked="true"], [aria-selected="true"], [aria-current="true"]') ||
      q('[aria-checked="true"], [aria-selected="true"], [aria-current="true"]', el)
    );
    const avatarSrc = q('[data-testid="menu-item-avatar"]', el)?.getAttribute('src')?.trim() || '';
    return { index, key: id, name, selected, avatarSrc };
  });
  const selectedItems = rawProfileItems.filter((item) => item.selected);
  const profileItems = rawProfileItems.filter((item) => item.name);
  const avatarName = avatar && (q('img[alt]', avatar)?.getAttribute('alt')?.trim() || avatar.getAttribute('alt')?.trim() || text(avatar)) || '';
  const avatarKey = avatar?.getAttribute('data-profile-id')?.trim() || '';
  const avatarSrc = avatar?.getAttribute('src')?.trim() || '';
  let profile = '';
  let profileKey = '';
  let profileAmbiguous = selectedItems.length > 1;
  if (rawProfileItems.length > 0) {
    if (selectedItems.length === 1 && selectedItems[0].name) {
      const selected = selectedItems[0];
      const nameConflict = !!(avatarName && avatarName !== selected.name);
      const keyConflict = !!(avatarKey && selected.key && avatarKey !== selected.key);
      const srcConflict = !!(avatarSrc && selected.avatarSrc && avatarSrc !== selected.avatarSrc);
      if (nameConflict || keyConflict || srcConflict) {
        profileAmbiguous = true;
      } else {
        profile = selected.name;
        profileKey = selected.key;
      }
    }
  } else {
    profile = avatarName;
    profileKey = avatarKey;
  }
  const blocked = !!q('[data-testid="page-error-title"]');
  const page = {
    signedOut, authenticated: !!(avatar && signOut) && !signedOut,
    menuTrigger: !!q('[data-testid="popover-menu-trigger"]') && !signedOut && !blocked,
    profile, profileKey, profileAmbiguous,
    options: profileItems.map(({ index, name, key, selected }) => ({ index, name, key, selected })),
    blocked,
  };
  if (signedOut || page.blocked || !/^\/(?:[a-z]{2}\/?)?$|^\/(?:[a-z]{2}\/)?channel\/[^/]+\/tvs\.sbd\.4000\/?$/i.test(location.pathname)) return page;
  const section = all('[data-testid="section-container"]').find((el) =>
    /^Continue Watching(?: on Apple TV)?$/i.test(text(q('[data-testid="header-title"]', el))));
  const watchlist = capability === 'watchlist';
  page.rows = [];
  for (const el of section ? all('li a', section) : []) {
    if (!URL.canParse(el.href)) {
      page.rows.push(null);
      continue;
    }
    const url = new URL(el.href);
    const entity = url.pathname.match(/^\/(?:[a-z]{2}\/)?(episode|show|movie)\/[^/]+\/(umc\.cmc\.[a-z0-9]+)\/?$/i);
    const badge = text(q('.progress-and-attribution', el));
    const label = text(q('span', el)) || el.getAttribute('aria-label')?.trim() || '';
    if (url.origin !== location.origin || !entity || !label) {
      page.rows.push(null);
      continue;
    }
    const [, type, key] = entity;
    if (/^In Watchlist$/i.test(badge)) {
      if (watchlist) page.rows.push(type === 'episode' ? null : { title: label, external_title_id: key, external_item_key: key });
      continue;
    }

    const playback = label.match(/^(.+?),\s*(.+),\s*S(\d+),\s*E(\d+),\s*(\d+)\s*min left$/i);
    const movie = type === 'movie' && label.match(/^(.+),\s*(\d+)\s*min left$/i);
    const showID = url.searchParams.get('showId');
    // Check even the other kind of tile so a broken membership badge cannot
    // silently make a watchlist record disappear.
    if (type === 'episode' && playback && /^umc\.cmc\.[a-z0-9]+$/i.test(showID || '')) {
      if (!watchlist) page.rows.push({
        title: playback[1], external_title_id: showID, external_episode_id: key,
        season_number: Number(playback[3]), episode_number: Number(playback[4]), remaining_seconds: Number(playback[5]) * 60,
      });
    } else if (movie) {
      if (!watchlist) page.rows.push({ title: movie[1], external_title_id: key, remaining_seconds: Number(movie[2]) * 60 });
    } else {
      page.rows.push(null);
    }
  }
  // The inline mixed shelf does not prove exhaustive watchlist membership.
  page.partial = watchlist;
  return page;
}
