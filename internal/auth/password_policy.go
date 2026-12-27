package auth

import (
	_ "embed"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrCommonPassword rejects a password that is long enough but easy to guess.
var ErrCommonPassword = errors.New("kata sandi terlalu mudah ditebak karena umum dipakai atau mirip nama atau email pemilik akun; gunakan kata sandi lain")

//go:embed common_passwords.txt
var commonPasswords string

// localCommonWords are easy guesses here that the public list misses, mostly
// because they are Indonesian, short, or the company's own name.
var localCommonWords = []string{
	"admin", "administrator", "inpartner", "instruktur", "jakarta", "katasandi",
	"pelatihan", "peserta", "qwerty", "rahasia", "sayang", "selamat", "welcome",
}

// maxGuessableSuffix is how many digits or symbols may follow a common word
// before the password stops counting as that word ("Password2026!").
const maxGuessableSuffix = 5

// CheckPasswordGuessable returns ErrCommonPassword when the password, or the
// word left without a short tail of digits and symbols, is a common password
// or belongs to the account owner's own name or email. Length is checked by
// the callers.
func CheckPasswordGuessable(password, email, fullName string) error {
	pw := strings.ToLower(strings.TrimSpace(password))
	word := strings.TrimRightFunc(pw, func(r rune) bool { return !unicode.IsLetter(r) })
	if utf8.RuneCountInString(pw)-utf8.RuneCountInString(word) > maxGuessableSuffix {
		word = pw
	}

	email = strings.ToLower(strings.TrimSpace(email))
	localPart, _, _ := strings.Cut(email, "@")
	names := strings.Fields(strings.ToLower(fullName))
	own := append([]string{email, localPart, strings.Join(names, ""), strings.Join(names, " ")}, names...)

	for _, candidate := range []string{pw, word} {
		if isCommonPassword(candidate) || slices.Contains(localCommonWords, candidate) {
			return ErrCommonPassword
		}
		// Very short names would match by accident.
		if utf8.RuneCountInString(candidate) >= 4 && slices.Contains(own, candidate) {
			return ErrCommonPassword
		}
	}
	return nil
}

func isCommonPassword(pw string) bool {
	return pw != "" && !strings.HasPrefix(pw, "#") && strings.Contains(commonPasswords, "\n"+pw+"\n")
}
