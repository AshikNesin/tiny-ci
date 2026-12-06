import { useQuery } from "@tanstack/react-query";
import { apiClient } from "@groot/shell/lib/api";

interface SetupStatus {
  setupNeeded: boolean;
}

/**
 * Whether the admin password still needs setting: `undefined` while loading.
 * A failed request reads as `false`, so sign-in stays reachable.
 */
export function useSetupStatus(): boolean | undefined {
  const { data, isError } = useQuery({
    queryKey: ["auth", "setup"],
    queryFn: () => apiClient.get<SetupStatus>("/auth/setup"),
    staleTime: 0,
    retry: false,
  });
  if (isError) return false;
  return data?.setupNeeded;
}
