import { requireNativeModule } from 'expo';

type KioskDevice = {
  createKey(): Promise<string>;
  sign(data: string): Promise<string>;
  elapsedRealtime(): number;
  startLockTask(): boolean;
  stopLockTask(): void;
};

export default requireNativeModule<KioskDevice>('KioskDevice');
