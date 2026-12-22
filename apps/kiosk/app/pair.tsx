import { useMutation, useQueryClient } from '@tanstack/react-query';
import { CameraView } from 'expo-camera';
import { router } from 'expo-router';
import { useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Pressable, Text, TextInput, View } from 'react-native';

import KioskDevice from '../modules/kiosk-device';
import { CameraGate } from '../src/CameraGate';
import { currentPairing, pair, problemCode, sync } from '../src/kiosk';
import { type PairingScan, readPairingQr } from '../src/pairingQr';

async function pairingError(error: unknown): Promise<string> {
  const errCode = (error as { code?: unknown }).code;
  if (errCode === 'untrusted_ca' || errCode === 'ca_not_in_chain' || errCode === 'ca_install_failed') {
    return 'untrusted_ca';
  }
  const code = await problemCode(error);
  if (code === 'invalid_pairing_code' || code === 'too_many_attempts') {
    return code;
  }
  return error instanceof TypeError || (error as Error).name === 'FetchError' ? 'network' : 'unknown';
}

export default function PairScreen() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const rejected = useRef<string | null>(null);
  const pairing = useMutation({
    mutationFn: async ({ scan }: { scan: PairingScan; raw?: string }) => {
      if (scan.ca && scan.url?.startsWith('https://')) {
        if (!(await KioskDevice.installInstanceCa(scan.url, scan.ca))) {
          throw Object.assign(new Error('untrusted_ca'), { code: 'untrusted_ca' });
        }
      }
      await pair(scan.code, scan.url);
      await sync().catch(() => 0);
    },
    onSuccess: async () => {
      queryClient.setQueryData(['pairing'], currentPairing());
      await queryClient.invalidateQueries();
      router.replace('/');
    },
    onError: async (e, { raw }: { scan: PairingScan; raw?: string }) => {
      const code = await pairingError(e);
      if (raw && code !== 'network') {
        rejected.current = raw;
        if (code === 'unknown') {
          setTimeout(() => {
            rejected.current = null;
          }, 5000);
        }
      }
      setError(code);
    },
  });

  const submit = (scan: PairingScan, raw?: string) => {
    setError(null);
    pairing.mutate({ scan, raw });
  };

  return (
    <View className="flex-1 flex-row bg-slate-100 p-8 gap-8">
      <View className="flex-1 overflow-hidden rounded-2xl bg-black">
        <CameraGate>
          <CameraView
            style={{ flex: 1 }}
            facing="front"
            barcodeScannerSettings={{ barcodeTypes: ['qr'] }}
            onBarcodeScanned={
              pairing.isPending
                ? undefined
                : ({ data }) => {
                    if (data === rejected.current) return;
                    const scan = readPairingQr(data);
                    if (scan) submit(scan, data);
                  }
            }
          />
        </CameraGate>
      </View>
      <View className="flex-1 justify-center gap-4">
        <Text className="text-3xl font-bold text-slate-900">{t('pair.title')}</Text>
        <Text className="text-lg text-slate-700">{t('pair.hint')}</Text>
        <TextInput
          testID="pairing-code"
          className="rounded-xl border border-slate-300 bg-white px-4 py-3 text-2xl tracking-widest"
          placeholder={t('pair.code')}
          autoCapitalize="characters"
          autoCorrect={false}
          maxLength={9}
          value={code}
          onChangeText={setCode}
        />
        <Pressable
          testID="pair"
          className="items-center rounded-xl bg-blue-700 py-4"
          disabled={pairing.isPending}
          onPress={() => submit({ code })}
        >
          <Text className="text-xl font-semibold text-white">
            {pairing.isPending ? t('pair.pairing') : t('pair.submit')}
          </Text>
        </Pressable>
        {error && <Text className="text-lg text-red-700">{t(`pair.errors.${error}`)}</Text>}
      </View>
    </View>
  );
}
