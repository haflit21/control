// Scenes of a room: buttons that start something larger than one device
// (« Lancer Jellyfin » in the living room). Their state does not come from
// Home Assistant: the server asks for it on demand, so this is a query of
// its own, refreshed quickly while a scene is starting.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, HttpError, JOURNAL_KEY } from './api';
import { pushToast } from './actions';

export type Scene = {
  id: string;
  name: string;
  icon: string;
  kind: 'jellyfin';
  state: 'off' | 'starting' | 'on' | 'unknown';
  note?: string;
};

const key = (room: string) => ['scenes', room] as const;

export function useScenes(room: string) {
  return useQuery<{ scenes: Scene[] }, HttpError>({
    queryKey: key(room),
    queryFn: () => api(`/api/rooms/${encodeURIComponent(room)}/scenes`),
    staleTime: 5_000,
    refetchInterval: (q) => (q.state.data?.scenes.some((s) => s.state === 'starting') ? 4_000 : 30_000),
  });
}

export function useSceneSwitch(room: string) {
  const qc = useQueryClient();
  return useMutation<{ ok: boolean; message?: string; scene: Scene }, HttpError, { scene: Scene; on: boolean }>({
    mutationFn: ({ scene, on }) => api(`/api/rooms/${encodeURIComponent(room)}/scenes/${encodeURIComponent(scene.id)}`, { method: 'POST', body: JSON.stringify({ on }) }),
    onSuccess: (res) => {
      qc.setQueryData<{ scenes: Scene[] }>(key(room), (d) => (d ? { scenes: d.scenes.map((s) => (s.id === res.scene.id ? res.scene : s)) } : d));
      if (res.message) pushToast({ title: res.message, tone: 'ok' });
      void qc.invalidateQueries({ queryKey: JOURNAL_KEY });
    },
    onError: (err) => {
      pushToast({ title: err?.body?.error ?? 'Pas de réponse du serveur', detail: err?.body?.detail, tone: 'error' });
      void qc.invalidateQueries({ queryKey: key(room) });
    },
  });
}
