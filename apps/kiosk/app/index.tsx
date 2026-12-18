import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useAudioPlayer } from 'expo-audio';
import { CameraView } from 'expo-camera';
import { Redirect } from 'expo-router';
import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Pressable, Text, View } from 'react-native';

import { CameraGate } from '../src/CameraGate';
import { currentPairing, pairedAt, record, scan, startLockTask, sync } from '../src/kiosk';
import { syncInterval } from '../src/pairingGrace';
import { KINDS, type Kind, type Pending, SELECTION_MS } from '../src/punch';
import { QueueBar } from '../src/QueueBar';

const MESSAGE_MS = 3000;

type Message = { tone: 'ok' | 'error'; text: string };

export default function PunchScreen() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const pairing = useQuery({ queryKey: ['pairing'], queryFn: currentPairing });
  const status = useQuery({
    queryKey: ['sync'],
    queryFn: sync,
    refetchInterval: () => syncInterval(pairedAt(), Date.now()),
    enabled: !!pairing.data,
  });
  const [pending, setPending] = useState<Pending | null>(null);
  const [message, setMessage] = useState<Message | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const okSound = useAudioPlayer(require('../assets/ok.wav'));
  const errorSound = useAudioPlayer(require('../assets/error.wav'));

  useEffect(() => {
    if (pairing.data) {
      startLockTask();
    }
  }, [pairing.data]);

  useEffect(() => {
    if (status.isFetched) {
      void queryClient.invalidateQueries({ queryKey: ['pairing'] });
      void queryClient.invalidateQueries({ queryKey: ['queue'] });
    }
  }, [status.dataUpdatedAt, status.errorUpdatedAt, status.isFetched, queryClient]);

  useEffect(() => () => clearTimeout(timer.current), []);

  if (pairing.isFetched && !pairing.data) {
    return <Redirect href="/pair" />;
  }

  const show = (next: Message) => {
    const sound = next.tone === 'ok' ? okSound : errorSound;
    void sound.seekTo(0);
    sound.play();
    setPending(null);
    setMessage(next);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setMessage(null), MESSAGE_MS);
  };

  const onScan = async (qr: string) => {
    setMessage(null);
    const result = await scan(qr);
    if ('rejected' in result) {
      show({ tone: 'error', text: t(`punch.rejected.${result.rejected}`) });
      return;
    }
    setPending(result.pending);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => show({ tone: 'error', text: t('punch.notSaved') }), SELECTION_MS);
  };

  const onChoose = async (selected: Pending, kind: Kind) => {
    const event = await record(selected, kind);
    if (!event) {
      show({ tone: 'error', text: t('punch.notSaved') });
      return;
    }
    const time = new Date(event.at).toLocaleTimeString('pl-PL');
    show({ tone: 'ok', text: `${t('punch.saved')}: ${t(`kinds.${kind}`)}, ${time}` });
    await queryClient.invalidateQueries({ queryKey: ['queue'] });
    void queryClient.refetchQueries({ queryKey: ['sync'] });
  };

  const scanning = !pending && !message;

  return (
    <View className="flex-1 bg-slate-100">
      <View className="flex-1 flex-row gap-8 p-8">
        <View className="flex-1 overflow-hidden rounded-2xl bg-black">
          <CameraGate>
            <CameraView
              style={{ flex: 1 }}
              facing="front"
              active={scanning}
              barcodeScannerSettings={{ barcodeTypes: ['qr'] }}
              onBarcodeScanned={scanning ? ({ data }) => void onScan(data) : undefined}
            />
          </CameraGate>
        </View>
        <View className="flex-1 justify-center gap-4">
          {message && (
            <View
              testID="punch-message"
              className={`rounded-2xl p-8 ${message.tone === 'ok' ? 'bg-green-600' : 'bg-red-600'}`}
            >
              <Text className="text-center text-3xl font-bold text-white">{message.text}</Text>
            </View>
          )}
          {pending && (
            <>
              <Text className="text-2xl font-bold text-slate-900">{t('punch.recognized')}</Text>
              <Text className="text-lg text-slate-700">{t('punch.choose')}</Text>
              <View className="flex-row flex-wrap gap-3">
                {KINDS.map((kind) => (
                  <Pressable
                    key={kind}
                    testID={`kind-${kind}`}
                    className="w-[48%] items-center rounded-xl bg-blue-700 py-5"
                    onPress={() => void onChoose(pending, kind)}
                  >
                    <Text className="text-xl font-semibold text-white">{t(`kinds.${kind}`)}</Text>
                  </Pressable>
                ))}
              </View>
            </>
          )}
          {scanning && <Text className="text-center text-3xl font-bold text-slate-900">{t('punch.scan')}</Text>}
        </View>
      </View>
      <QueueBar online={status.isSuccess} onSendNow={() => void status.refetch()} />
    </View>
  );
}
