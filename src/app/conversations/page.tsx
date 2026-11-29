import { Workspace } from '../components/workspace';

export default async function Page({ searchParams }: { searchParams: Promise<{ signup?: string; join?: string }> }) {
  const { signup, join } = await searchParams;
  return <Workspace view="conversations" initialMode={signup === '1' ? 'signup' : 'login'} joiningTeam={join === '1'} />;
}
