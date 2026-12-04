async function collect(input, browser) {
  const target = provider.targets[input?.capability];
  const fallback = target || provider.home;
  const result = (snapshot, url, reason) => collectionResult(snapshot, input, url, fallback, new Date().toISOString(), reason);
  if (!target || !Number.isSafeInteger(input.timeoutMs) || input.timeoutMs < 1) {
    return result({}, fallback, 'invalid_collect_input');
  }
  const end = Date.now() + input.timeoutMs;
  const profileName = targetName(input);
  const inspectArgs = { capability: input.capability, profileName, profileOptions: provider.profileOptions };

  let tab;
  let url = fallback;
  let snapshot = {};
  let output;
  let timer;
  const deadline = new Promise((resolve) => { timer = browser.delay(input.timeoutMs, resolve); });
  const expired = Symbol('expired');
  const remaining = () => {
    const ms = end - Date.now();
    if (ms < 1) throw expired;
    return ms;
  };
  const bounded = async (run) => {
    const ms = remaining();
    const value = await Promise.race([run(ms), deadline.then(() => expired)]);
    if (value === expired) throw expired;
    remaining();
    return value;
  };
  const trusted = (raw) => {
    const destination = new URL(raw);
    return destination.origin === new URL(provider.home).origin && !destination.username && !destination.password;
  };
  const goto = async (destination) => {
    if (!trusted(destination)) throw Error('unexpected navigation target');
    await bounded((timeout) => tab.goto(destination, { waitUntil: 'domcontentloaded', timeout }));
  };
  const inspect = async () => {
    url = await bounded(async () => tab.url());
    snapshot = await bounded(() => tab.evaluate(inspectPage, inspectArgs));
    return snapshot;
  };
  const pause = () => bounded(() => browser.sleep(200));
  const waitFor = async (ready, patience = 5000) => {
    const settle = Math.min(end, Date.now() + patience);
    do {
      await inspect();
      if (snapshot.signedOut || snapshot.blocked || !trusted(url) || ready(snapshot) || Date.now() >= settle) return;
      await pause();
    } while (true);
  };
  const click = (locator) => bounded((timeout) => locator.click({ timeout }));
  const showProfileMenu = async () => {
    const menu = tab.locator(provider.profileMenu);
    if (await bounded(() => menu.isVisible())) {
      await click(menu);
      await waitFor((page) => provider.openMenuForAuth ? page.authenticated :
        page.options?.length || (!profileName && page.profile), 1500);
    }
  };
  let expectedProfile = profileName;
  const profileReady = (page) => page.authenticated && page.profile && (!expectedProfile || page.profile === expectedProfile);

  async function selectProfile() {
    await waitFor((page) => page.authenticated || page.gate || provider.openMenuForAuth && !!page.profile);
    if (snapshot.signedOut || snapshot.blocked || !trusted(url)) return;
    if (provider.profileMenu && !snapshot.gate && !profileReady(snapshot)) await showProfileMenu();
    if (snapshot.signedOut || snapshot.blocked || !trusted(url) || !provider.profileOptions || profileReady(snapshot)) return;
    if (snapshot.options?.length !== 1) return;
    await click(tab.locator(provider.profileOptions).nth(snapshot.options[0].index));
    await waitFor(profileReady);
  }

  async function paginate() {
    if ((!provider.more && !provider.scroll) || !snapshot.rows?.length) return;
    // Compare the actual rows after each append. An unchanged page with a
    // remaining control stays partial. Never turn a stalled load into removals.
    while (snapshot.more && snapshot.rows.length < maxItems(input)) {
      const priorLength = snapshot.rows.length;
      const prior = JSON.stringify(snapshot.rows);
      const control = tab.locator(provider.more || provider.scroll).first();
      if (!(await bounded(() => control.isVisible()))) return;
      if (provider.more) await click(control);
      else await bounded((timeout) => control.scrollIntoViewIfNeeded({ timeout }));
      await waitFor((page) => !page.more || JSON.stringify(page.rows) !== prior, 2000);
      if (snapshot.signedOut || snapshot.blocked || !trusted(url) || !profileReady(snapshot) ||
          !snapshot.rows?.length || JSON.stringify(snapshot.rows) === prior) return;
      // Verified pagination is append-only. A replaced/virtualized grid is
      // incomplete even if its pagination control disappears.
      if (JSON.stringify(snapshot.rows.slice(0, priorLength)) !== prior) {
        snapshot.partial = true;
        return;
      }
    }
  }

  try {
    // Own the tab handle before starting bounded navigation. Racing the open
    // itself could lose the handle and leave a late-opening tab behind.
    tab = await browser.openTab('about:blank');
    remaining();
    const needsHome = provider.profileOptions || provider.scroll;
    await goto(needsHome ? provider.home : target);
    await selectProfile();
    if (profileReady(snapshot) && trusted(url) && !snapshot.signedOut && !snapshot.blocked) {
      expectedProfile = snapshot.profile;
      const destination = provider.scroll && input.capability === 'watchlist' ? snapshot.watchlistURL : target;
      if (needsHome && destination && destination !== provider.home && url !== destination &&
          !snapshot.rows?.length && !snapshot.empty) {
        await goto(destination);
        await waitFor((page) => page.authenticated);
        if (provider.profileOptions && !snapshot.profile && snapshot.authenticated && trusted(url)) await showProfileMenu();
      }
      await waitFor((page) => page.empty || page.rows?.length);
      if (profileReady(snapshot) && trusted(url)) await paginate();
    }
    output = result(snapshot, url, !trusted(url) ? 'unexpected_provider_origin' :
      expectedProfile && snapshot.profile !== expectedProfile ? 'provider_profile_unverified' : undefined);
  } catch (err) {
    output = result(snapshot, url, err === expired ? 'collector_deadline_exceeded' : 'browser_operation_failed');
  } finally {
    if (timer !== undefined) browser.cancelDelay(timer);
    if (tab) {
      try {
        await browser.closeTab(tab);
      } catch {
        output = result({}, url, 'tab_cleanup_failed');
      }
    }
  }
  return output;
}

// The Go preamble decodes strict Base64 JSON in the REPL sandbox.
const output = await collect(COLLECT_INPUT, {
  openTab, closeTab, sleep,
  delay: (ms, callback) => typeof setTimeout === 'function' ? setTimeout(callback, ms) :
    void sleep(ms).then(callback),
  cancelDelay: (timer) => clearTimeout(timer),
});
console.log('MEDIAHUB_RESULT:' + JSON.stringify(output));
