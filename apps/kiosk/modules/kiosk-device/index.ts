import { requireNativeModule } from 'expo';

type KioskDevice = {
  createKey(): Promise<string>;
  sign(data: string): Promise<string>;
  installInstanceCa(url: string, sha256: string): Promise<boolean>;
  elapsedRealtime(): number;
  startLockTask(): boolean;
  stopLockTask(): void;
};

export default requireNativeModule<KioskDevice>('KioskDevice');
