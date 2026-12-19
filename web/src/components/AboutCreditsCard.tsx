export function AboutCreditsCard() {
  return (
    <section
      aria-labelledby="about-credits-heading"
      className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm space-y-4"
    >
      <h3 id="about-credits-heading" className="text-lg font-semibold text-white">
        About &amp; Credits
      </h3>

      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:gap-4">
        <img
          src="/icons/tmdb-logo.svg"
          alt="TMDB logo"
          className="h-5 w-auto shrink-0 self-start sm:self-center"
        />
        <p className="text-sm text-slate-300">
          This product uses the TMDB API but is not endorsed or certified by TMDB.
        </p>
      </div>

      <p className="text-xs leading-relaxed text-slate-400">
        TMDB logo sourced unmodified from{' '}
        <a
          href="https://www.themoviedb.org/about/logos-attribution"
          target="_blank"
          rel="noreferrer"
          className="text-sky-400 underline hover:text-sky-300"
        >
          themoviedb.org/about/logos-attribution
        </a>
        . Optional local streaming provider integrations (Netflix, Prime Video, Disney+, HBO Max,
        Apple TV+, and Rakuten Viki) are provided strictly for personal household use and are not
        affiliated with, endorsed by, or sponsored by any streaming service.
      </p>
    </section>
  );
}
