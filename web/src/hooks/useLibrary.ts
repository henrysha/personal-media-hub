import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { fetchSession } from '../api/client';

/**
 * Returns the active viewer profile ID from the cached session.
 * Reuses the ['session'] query populated by the app shell.
 */
export function useActiveProfileId(): string | null {
  const sessionQuery = useQuery({
    queryKey: ['session'],
    queryFn: ({ signal }) => fetchSession(signal),
    staleTime: 60_000,
    retry: false,
  });
  return sessionQuery.data?.active_profile_id ?? null;
}

/** Invalidates every query that depends on library/watch-history state. */
export function invalidateTracking(queryClient: QueryClient): Promise<void[]> {
  return Promise.all(
    ['library', 'library-entry', 'home', 'history', 'recommendations'].map((key) =>
      queryClient.invalidateQueries({ queryKey: [key] }),
    ),
  );
}

export function useInvalidateTracking(): () => Promise<void[]> {
  const queryClient = useQueryClient();
  return () => invalidateTracking(queryClient);
}
