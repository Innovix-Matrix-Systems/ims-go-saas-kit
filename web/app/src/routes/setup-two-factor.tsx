import { createFileRoute, redirect, useNavigate } from '@tanstack/react-router'
import { useState } from 'react'
import { getSetupOnlySession, signOut, startSession } from '../auth/session'
import { AuthCard } from '../components/form'
import { TwoFactorSetup } from '../components/TwoFactorSetup'
import { Button } from '../components/ui'
import { useT } from '../i18n'

// The organization requires two-factor authentication and the sign-in only
// produced a setup-only session: the user turns it on here, and the server
// replaces it with a full one.

export const Route = createFileRoute('/setup-two-factor')({
  beforeLoad: () => {
    if (!getSetupOnlySession()) throw redirect({ to: '/login' })
  },
  component: SetupTwoFactorPage,
})

function SetupTwoFactorPage() {
  const t = useT()
  const navigate = useNavigate()
  // As it was on opening the page: confirming replaces the setup-only session.
  const [setup] = useState(getSetupOnlySession)

  return (
    <AuthCard
      title={t('twoFactor.setupTitle')}
      subtitle={t('twoFactor.setupSubtitle')}
      footer={
        <Button variant="ghost" icon="logout" onClick={() => void signOut().then(() => navigate({ to: '/login' }))}>
          {t('common.signOut')}
        </Button>
      }
    >
      <TwoFactorSetup
        token={setup?.token}
        remember={setup?.remember}
        // The server has already replaced the session, so mark it signed in
        // now: a reload on the recovery codes must not return to setup.
        onConfirmed={(result) => startSession(result.token, setup?.remember ?? false)}
        onDone={() => void navigate({ to: '/' })}
      />
    </AuthCard>
  )
}
