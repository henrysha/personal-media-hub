import { createContext, useContext } from 'react';
import { useQueryClient, type QueryClient } from '@tanstack/react-query';

export const ActiveProfileContext = createContext<string | null>(null);

export function useActiveProfileId(): string | null {
  return useContext(ActiveProfileContext);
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
