import { useEffect } from 'react'

// accountForm.js is what the Account page forms share besides their markup.

// useFocusOnError moves focus to the form control named by focus.field each
// time focus.n changes, so a field error is announced where the keyboard is.
export function useFocusOnError(formRef, focus) {
  useEffect(() => {
    if (focus.n) formRef.current?.elements.namedItem(focus.field)?.focus()
  }, [formRef, focus])
}

// fieldFor names the request field an error refers to: a wrong password
// belongs to credential, and otherwise the server's detail starts with the
// field it rejected (display_name, new_password, ...). An error about none of
// them stays at the form.
export function fieldFor(error, names, credential) {
  if (error.code === 'invalid_credentials') return credential ?? null
  return names.find(name => error.detail.startsWith(name)) ?? null
}
