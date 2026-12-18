import { useCameraPermissions } from 'expo-camera';
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Pressable, Text, View } from 'react-native';

export function CameraGate({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  const [permission, request] = useCameraPermissions();
  if (permission?.granted) {
    return children;
  }
  return (
    <View className="flex-1 items-center justify-center gap-4 p-6">
      <Text className="text-center text-lg text-white">{t('punch.cameraPermission')}</Text>
      <Pressable className="rounded-xl bg-white px-6 py-3" onPress={request}>
        <Text className="text-lg font-semibold">{t('punch.allowCamera')}</Text>
      </Pressable>
    </View>
  );
}
