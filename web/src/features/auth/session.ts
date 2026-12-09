import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getSession, type Session } from "./api";

const sessionKey = ["auth", "session"] as const;

export function useSession() {
  return useQuery({
    queryKey: sessionKey,
    queryFn: ({ signal }) => getSession(signal),
    staleTime: 30_000,
    retry: false,
  });
}

export function useUpdateSession() {
  const queryClient = useQueryClient();
  return async (session: Session) => {
    await queryClient.cancelQueries({ queryKey: sessionKey, exact: true });
    queryClient.setQueryData(sessionKey, session);
  };
}
