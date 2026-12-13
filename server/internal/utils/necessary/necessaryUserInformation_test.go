package necessary

import (
	"context"
	"testing"

	"github.com/google/uuid"

	pkgErrors "pkg/errors"
	"pkg/testUtils"
	"server/internal/utils/contextKeys"
	"server/internal/utils/errors"
)

func TestExtractNecessaryFromCtx(t *testing.T) {

	userID := uuid.New()

	tests := []struct {
		name          string
		ctx           context.Context
		wantNecessary NecessaryUserInformation
		wantErr       error
	}{
		{
			name:          "1. Успешное извлечение информации из контекста",
			ctx:           contextKeys.SetDeviceID(contextKeys.SetUserID(context.Background(), userID), "deviceID"),
			wantNecessary: NecessaryUserInformation{UserID: userID, DeviceID: "deviceID"},
		},
		{
			name:    "2. Отсутствующий UserID в контексте",
			ctx:     contextKeys.SetDeviceID(context.Background(), "deviceID"),
			wantErr: errors.InternalServer.New(""),
		},
		{
			name:    "3. Отсутствующий DeviceID в контексте",
			ctx:     contextKeys.SetUserID(context.Background(), userID),
			wantErr: errors.InternalServer.New(""),
		},
		{
			name:    "4. Отсутствующие оба значения в контексте",
			ctx:     context.Background(),
			wantErr: errors.InternalServer.New(""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotNecessary, gotErr := extractNecessaryFromCtx(tt.ctx)
			testUtils.CheckError(t, tt.wantErr, gotErr, false)
			testUtils.CheckStruct(t, tt.wantNecessary, gotNecessary)
		})
	}
}

func TestSetNecessary(t *testing.T) {

	ctx := context.Background()
	necessary := NecessaryUserInformation{
		UserID:   uuid.New(),
		DeviceID: "deviceID",
	}

	t.Run("1. Успешное заполнение структуры с заполненными дополнительными полями", func(t *testing.T) {

		type destStruct struct {
			Field     string
			Necessary NecessaryUserInformation
		}

		dest := destStruct{
			Field: "field",
		}

		expected := destStruct{
			Field:     "field",
			Necessary: necessary,
		}

		gotErr := setNecessary(ctx, necessary, &dest)
		testUtils.CheckError(t, nil, gotErr, false)
		testUtils.CheckStruct(t, dest, expected)
	})
	t.Run("2. Игнорирование поля, если нет необходимой вложенной структуры", func(t *testing.T) {

		type destStruct struct {
			Field string
		}

		dest := destStruct{
			Field: "field",
		}

		expected := destStruct{
			Field: "field",
		}

		gotErr := setNecessary(ctx, necessary, &dest)
		testUtils.CheckError(t, nil, gotErr, false)
		testUtils.CheckStruct(t, dest, expected)
	})
	t.Run("3. Передача в функцию копии структуры вместо указателя", func(t *testing.T) {
		type destStruct struct{}
		dest := destStruct{}
		gotErr := setNecessary(ctx, necessary, dest)
		testUtils.CheckError(t, pkgErrors.Default.New(""), gotErr, false)
	})
}
