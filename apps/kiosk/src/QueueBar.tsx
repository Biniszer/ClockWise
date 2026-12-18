import { useQuery } from '@tanstack/react-query';
import Constants from 'expo-constants';
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Modal, Pressable, Text, View } from 'react-native';

import { currentAnchor, currentPairing, deviceName, queueStats } from './kiosk';

function formatTime(iso: string | number) {
  return new Date(iso).toLocaleString('pl-PL');
}

export function QueueBar({ online, onSendNow }: { online: boolean; onSendNow: () => void }) {
  const { t } = useTranslation();
  const [details, setDetails] = useState(false);
  const stats = useQuery({ queryKey: ['queue'], queryFn: queueStats, refetchInterval: 5_000 });
  const anchor = currentAnchor();
  const lastSent = stats.data?.lastSentAt ? formatTime(stats.data.lastSentAt) : t('queue.never');

  return (
    <>
      <Pressable
        testID="queue-bar"
        className="flex-row items-center gap-6 bg-slate-800 px-8 py-3"
        delayLongPress={800}
        onLongPress={() => setDetails(true)}
      >
        <Text className={`text-lg font-semibold ${online ? 'text-green-400' : 'text-amber-400'}`}>
          {online ? t('queue.online') : t('queue.offline')}
        </Text>
        <Text testID="queue-waiting" className="text-lg text-white">
          {t('queue.waiting', { count: stats.data?.waiting ?? 0 })}
        </Text>
        <Text className="text-lg text-white">{t('queue.lastSent', { time: lastSent })}</Text>
      </Pressable>
      <Modal visible={details} transparent animationType="fade" onRequestClose={() => setDetails(false)}>
        <View className="flex-1 items-center justify-center bg-black/50">
          <View className="w-[32rem] gap-3 rounded-2xl bg-white p-8">
            <Text className="text-lg">
              {t('queue.anchor')}:{' '}
              {anchor ? `${formatTime(anchor.serverTime)} (${anchor.elapsed} ms)` : t('queue.noAnchor')}
            </Text>
            <Text className="text-lg">
              {t('queue.device')}: {deviceName() || currentPairing()?.deviceId || '—'}
            </Text>
            <Text className="text-lg">
              {t('queue.version')}: {Constants.expoConfig?.version}
            </Text>
            <View className="flex-row gap-3 pt-4">
              <Pressable
                testID="send-now"
                className="flex-1 items-center rounded-xl bg-blue-700 py-3"
                onPress={onSendNow}
              >
                <Text className="text-lg font-semibold text-white">{t('queue.sendNow')}</Text>
              </Pressable>
              <Pressable className="flex-1 items-center rounded-xl bg-slate-200 py-3" onPress={() => setDetails(false)}>
                <Text className="text-lg font-semibold">{t('queue.close')}</Text>
              </Pressable>
            </View>
          </View>
        </View>
      </Modal>
    </>
  );
}
